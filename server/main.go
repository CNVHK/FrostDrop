package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Item struct {
	ID         string `json:"id"`
	Type       string `json:"type"` // "file" | "text"
	Text       string `json:"text,omitempty"`
	Filename   string `json:"filename,omitempty"`
	StoredName string `json:"stored_name,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Mime       string `json:"mime,omitempty"`
	Sender     string `json:"sender,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	ExpiresAt  int64  `json:"expires_at"`
}

type Store struct {
	mu       sync.RWMutex
	items    []Item
	dataDir  string
	filesDir string
	metaPath string
	ttl      time.Duration
	maxBytes int64
}

func NewStore(dataDir string, ttlDays int, maxGB int64) (*Store, error) {
	filesDir := filepath.Join(dataDir, "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		return nil, err
	}
	s := &Store{
		dataDir:  dataDir,
		filesDir: filesDir,
		metaPath: filepath.Join(dataDir, "items.json"),
		ttl:      time.Duration(ttlDays) * 24 * time.Hour,
		maxBytes: maxGB * 1024 * 1024 * 1024,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.metaPath)
	if os.IsNotExist(err) {
		s.items = []Item{}
		return nil
	}
	if err != nil {
		return err
	}
	var items []Item
	if len(data) > 0 {
		if err := json.Unmarshal(data, &items); err != nil {
			return err
		}
	}
	s.items = items
	return nil
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.metaPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.metaPath)
}

func (s *Store) List() []Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().Unix()
	out := make([]Item, 0, len(s.items))
	for _, it := range s.items {
		if it.ExpiresAt > now {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

func (s *Store) Get(id string) (Item, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().Unix()
	for _, it := range s.items {
		if it.ID == id && it.ExpiresAt > now {
			return it, true
		}
	}
	return Item{}, false
}

func (s *Store) Add(it Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append([]Item{it}, s.items...)
	return s.saveLocked()
}

func (s *Store) Delete(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	var target Item
	for i, it := range s.items {
		if it.ID == id {
			idx = i
			target = it
			break
		}
	}
	if idx == -1 {
		return false, nil
	}
	if target.StoredName != "" {
		_ = os.Remove(filepath.Join(s.filesDir, target.StoredName))
	}
	s.items = append(s.items[:idx], s.items[idx+1:]...)
	return true, s.saveLocked()
}

func (s *Store) Cleanup() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	changed := false

	kept := make([]Item, 0, len(s.items))
	var totalBytes int64
	for _, it := range s.items {
		if it.ExpiresAt <= now {
			if it.StoredName != "" {
				_ = os.Remove(filepath.Join(s.filesDir, it.StoredName))
			}
			changed = true
			continue
		}
		if it.Type == "file" && it.StoredName != "" {
			if _, err := os.Stat(filepath.Join(s.filesDir, it.StoredName)); os.IsNotExist(err) {
				changed = true
				continue
			}
			totalBytes += it.Size
		}
		kept = append(kept, it)
	}

	if s.maxBytes > 0 && totalBytes > s.maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].CreatedAt < kept[j].CreatedAt
		})
		trimmed := make([]Item, 0, len(kept))
		for _, it := range kept {
			if totalBytes > s.maxBytes && it.Type == "file" && it.StoredName != "" {
				_ = os.Remove(filepath.Join(s.filesDir, it.StoredName))
				totalBytes -= it.Size
				changed = true
				continue
			}
			trimmed = append(trimmed, it)
		}
		kept = trimmed
	}

	if changed {
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].CreatedAt > kept[j].CreatedAt
		})
		s.items = kept
		_ = s.saveLocked()
	}
	return changed
}

type Broker struct {
	mu      sync.Mutex
	clients map[chan struct{}]struct{}
}

func NewBroker() *Broker {
	return &Broker{clients: make(map[chan struct{}]struct{})}
}

func (b *Broker) Subscribe() chan struct{} {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *Broker) Unsubscribe(ch chan struct{}) {
	b.mu.Lock()
	delete(b.clients, ch)
	b.mu.Unlock()
	close(ch)
}

func (b *Broker) Notify() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func newID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%d_%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func sanitizeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "file.bin"
	}
	var sb strings.Builder
	for _, r := range name {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\x00':
			sb.WriteByte('_')
		default:
			sb.WriteRune(r)
		}
	}
	res := sb.String()
	if len(res) > 180 {
		ext := filepath.Ext(res)
		base := strings.TrimSuffix(res, ext)
		if len(base) > 150 {
			base = base[:150]
		}
		res = base + ext
	}
	return res
}

func checkToken(got, expected string) bool {
	if got == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func isAuthorized(r *http.Request, token string) bool {
	if checkToken(r.Header.Get("X-Token"), token) {
		return true
	}
	if checkToken(r.URL.Query().Get("token"), token) {
		return true
	}
	if c, err := r.Cookie("drop_token"); err == nil && checkToken(c.Value, token) {
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	addr := getenv("DROP_ADDR", "127.0.0.1:18080")
	dataDir := getenv("DROP_DATA_DIR", "/var/lib/cnvhk-drop")
	token := os.Getenv("DROP_TOKEN")
	if token == "" {
		log.Fatal("DROP_TOKEN is required")
	}
	ttlDays, _ := strconv.Atoi(getenv("DROP_TTL_DAYS", "7"))
	if ttlDays <= 0 {
		ttlDays = 7
	}
	maxGB, _ := strconv.ParseInt(getenv("DROP_MAX_GB", "20"), 10, 64)
	if maxGB <= 0 {
		maxGB = 20
	}

	store, err := NewStore(dataDir, ttlDays, maxGB)
	if err != nil {
		log.Fatalf("init store failed: %v", err)
	}
	broker := NewBroker()

	store.Cleanup()
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			if store.Cleanup() {
				broker.Notify()
			}
		}
	}()

	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, indexHTML)
	})

	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		_, _ = io.WriteString(w, manifestJSON)
	})

	mux.HandleFunc("/icon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = io.WriteString(w, iconSVG)
	})

	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(iconPNG)
	})

	mux.HandleFunc("/api/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if !checkToken(strings.TrimSpace(req.Token), token) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "口令错误"})
			return
		}
		secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
		http.SetCookie(w, &http.Cookie{
			Name:     "drop_token",
			Value:    token,
			Path:     "/",
			MaxAge:   365 * 24 * 3600,
			HttpOnly: true,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("/api/logout", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{
			Name:     "drop_token",
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("/api/items", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorized(r, token) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, store.List())
	})

	mux.HandleFunc("/api/items/", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorized(r, token) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/items/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodDelete {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ok, err := store.Delete(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		broker.Notify()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("/api/text", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorized(r, token) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var text, sender string
		ct := r.Header.Get("Content-Type")
		if strings.Contains(ct, "application/json") {
			var req struct {
				Text   string `json:"text"`
				Sender string `json:"sender"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 2*1024*1024)).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			text = req.Text
			sender = req.Sender
		} else {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			text = r.FormValue("text")
			sender = r.FormValue("sender")
		}
		if strings.TrimSpace(text) == "" {
			http.Error(w, "empty text", http.StatusBadRequest)
			return
		}
		if sender == "" {
			sender = r.Header.Get("X-Sender")
		}
		if sender == "" {
			sender = "Web"
		}
		now := time.Now()
		it := Item{
			ID:        newID(),
			Type:      "text",
			Text:      text,
			Sender:    sender,
			CreatedAt: now.Unix(),
			ExpiresAt: now.Add(store.ttl).Unix(),
		}
		if err := store.Add(it); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		broker.Notify()
		writeJSON(w, http.StatusOK, it)
	})

	mux.HandleFunc("/api/upload", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorized(r, token) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "invalid multipart request", http.StatusBadRequest)
			return
		}
		sender := r.Header.Get("X-Sender")
		if sender == "" {
			sender = "Web"
		}
		var created []Item
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			origName := part.FileName()
			if origName == "" {
				if part.FormName() == "sender" {
					b, _ := io.ReadAll(io.LimitReader(part, 128))
					if s := strings.TrimSpace(string(b)); s != "" {
						sender = s
					}
				}
				_ = part.Close()
				continue
			}

			safeName := sanitizeFilename(origName)
			id := newID()
			stored := id + "_" + safeName
			dstPath := filepath.Join(store.filesDir, stored)
			f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
			if err != nil {
				_ = part.Close()
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			written, copyErr := io.Copy(f, part)
			closeErr := f.Close()
			_ = part.Close()
			if copyErr != nil || closeErr != nil {
				_ = os.Remove(dstPath)
				http.Error(w, "upload write failed", http.StatusInternalServerError)
				return
			}

			mimeType := part.Header.Get("Content-Type")
			if mimeType == "" || mimeType == "application/octet-stream" {
				if detected := mime.TypeByExtension(filepath.Ext(safeName)); detected != "" {
					mimeType = detected
				} else {
					mimeType = "application/octet-stream"
				}
			}

			now := time.Now()
			it := Item{
				ID:         id,
				Type:       "file",
				Filename:   safeName,
				StoredName: stored,
				Size:       written,
				Mime:       mimeType,
				Sender:     sender,
				CreatedAt:  now.Unix(),
				ExpiresAt:  now.Add(store.ttl).Unix(),
			}
			if err := store.Add(it); err != nil {
				_ = os.Remove(dstPath)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			created = append(created, it)
		}
		if len(created) == 0 {
			http.Error(w, "no file uploaded", http.StatusBadRequest)
			return
		}
		go store.Cleanup()
		broker.Notify()
		writeJSON(w, http.StatusOK, created)
	})

	mux.HandleFunc("/api/file/", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorized(r, token) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/file/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		it, ok := store.Get(id)
		if !ok || it.Type != "file" || it.StoredName == "" {
			http.NotFound(w, r)
			return
		}
		fullPath := filepath.Join(store.filesDir, it.StoredName)
		if _, err := os.Stat(fullPath); err != nil {
			http.NotFound(w, r)
			return
		}
		disp := "attachment"
		if r.URL.Query().Get("preview") == "1" {
			disp = "inline"
		}
		encodedName := url.PathEscape(it.Filename)
		w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=\"%s\"; filename*=UTF-8''%s", disp, it.Filename, encodedName))
		if it.Mime != "" {
			w.Header().Set("Content-Type", it.Mime)
		}
		http.ServeFile(w, r, fullPath)
	})

	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorized(r, token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch := broker.Subscribe()
		defer broker.Unsubscribe(ch)

		_, _ = io.WriteString(w, ": connected\n\n")
		flusher.Flush()

		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-ch:
				_, _ = io.WriteString(w, "event: update\ndata: refresh\n\n")
				flusher.Flush()
			case <-ticker.C:
				_, _ = io.WriteString(w, ": ping\n\n")
				flusher.Flush()
			}
		}
	})

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}
	log.Printf("cnvhk-drop listening on %s (data=%s, ttl=%dd, max=%dGB)", addr, dataDir, ttlDays, maxGB)
	log.Fatal(srv.ListenAndServe())
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

//go:embed icon.png
var iconPNG []byte

const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="16" fill="#0f172a"/><path d="M32 14v24m0 0l-9-9m9 9l9-9M16 44v4a4 4 0 004 4h24a4 4 0 004-4v-4" stroke="#38bdf8" stroke-width="4.5" stroke-linecap="round" stroke-linejoin="round" fill="none"/></svg>`

const manifestJSON = `{
  "name": "FrostDrop 霜传",
  "short_name": "FrostDrop",
  "start_url": "/",
  "display": "standalone",
  "background_color": "#0b1120",
  "theme_color": "#0f172a",
  "icons": [
    {
      "src": "/icon.png",
      "sizes": "192x192",
      "type": "image/png"
    }
  ]
}`

const indexHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=1.0, user-scalable=no">
<meta name="theme-color" content="#070d19">
<meta name="apple-mobile-web-app-capable" content="yes">
<title>FrostDrop 霜传</title>
<link rel="icon" href="/icon.png" type="image/png">
<link rel="manifest" href="/manifest.json">
<style>
  :root {
    --bg: #070d19;
    --glass: rgba(15, 25, 45, 0.72);
    --glass-hover: rgba(24, 39, 68, 0.84);
    --border: rgba(186, 230, 253, 0.14);
    --border-bright: rgba(125, 211, 252, 0.45);
    --text: #f1f5f9;
    --muted: #94a3b8;
    --accent: #38bdf8;
    --ice: #bae6fd;
    --accent-bg: rgba(56, 189, 248, 0.15);
    --danger: #f87171;
    --ok: #34d399;
  }
  * { box-sizing: border-box; -webkit-tap-highlight-color: transparent; }
  body {
    margin: 0; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", "Microsoft YaHei", sans-serif;
    background:
      radial-gradient(ellipse 80% 55% at 20% -10%, rgba(56, 189, 248, 0.16), transparent 60%),
      radial-gradient(ellipse 70% 50% at 85% 0%, rgba(129, 140, 248, 0.13), transparent 55%),
      linear-gradient(180deg, #070d19 0%, #0b1426 55%, #0d1b35 100%);
    background-attachment: fixed;
    color: var(--text); min-height: 100vh; overflow-x: hidden;
  }
  #snowCanvas {
    position: fixed; inset: 0; width: 100%; height: 100%;
    pointer-events: none; z-index: 1; transition: opacity .35s ease;
  }
  .wrap { position: relative; z-index: 2; max-width: 740px; margin: 0 auto; padding: 18px 16px 48px; }
  header {
    display: flex; align-items: center; justify-content: space-between;
    padding: 10px 4px 16px; border-bottom: 1px solid var(--border); margin-bottom: 16px;
  }
  .brand { display: flex; align-items: center; gap: 10px; font-weight: 700; font-size: 17px; letter-spacing: 0.2px; }
  .brand img { width: 28px; height: 28px; filter: drop-shadow(0 0 8px rgba(56,189,248,0.35)); }
  .badge {
    font-size: 11px; color: var(--ice); background: var(--accent-bg);
    border: 1px solid rgba(186,230,253,0.18); padding: 2px 9px; border-radius: 999px; font-weight: 500;
  }
  .header-btns { display: flex; gap: 8px; align-items: center; }
  .btn-ghost {
    background: rgba(15, 25, 45, 0.55); color: var(--muted); border: 1px solid var(--border);
    backdrop-filter: blur(12px); -webkit-backdrop-filter: blur(12px);
    border-radius: 9px; padding: 6px 10px; font-size: 12px; cursor: pointer;
    display: inline-flex; align-items: center; gap: 5px; transition: all .2s ease;
  }
  .btn-ghost:hover { color: var(--text); border-color: var(--border-bright); transform: translateY(-1px); }
  .btn-ghost.active { color: var(--ice); border-color: var(--accent); background: var(--accent-bg); }
  .composer {
    background: var(--glass); border: 1px solid var(--border); border-radius: 18px;
    backdrop-filter: blur(18px); -webkit-backdrop-filter: blur(18px);
    box-shadow: 0 12px 32px rgba(0,0,0,0.32), inset 0 1px 0 rgba(255,255,255,0.08);
    padding: 14px; margin-bottom: 18px; transition: all .25s cubic-bezier(.22,1,.36,1);
  }
  .composer.dragover { border-color: var(--accent); box-shadow: 0 0 0 3px rgba(56,189,248,0.18), 0 16px 36px rgba(0,0,0,0.4); }
  textarea {
    width: 100%; background: rgba(7, 13, 25, 0.55); color: var(--text); border: 1px solid var(--border);
    border-radius: 12px; padding: 11px 12px; font-size: 14px; resize: vertical; min-height: 74px;
    outline: none; font-family: inherit; transition: border-color .2s;
  }
  textarea:focus { border-color: var(--accent); }
  textarea::placeholder { color: #64748b; }
  .actions { display: flex; gap: 8px; margin-top: 11px; align-items: center; flex-wrap: wrap; }
  .btn {
    border: none; border-radius: 11px; padding: 9px 15px; font-size: 13.5px; font-weight: 600;
    cursor: pointer; display: inline-flex; align-items: center; gap: 6px;
    transition: all .18s cubic-bezier(.22,1,.36,1); text-decoration: none;
  }
  .btn:active { transform: scale(0.97); }
  .btn-primary {
    background: linear-gradient(135deg, #38bdf8, #60a5fa); color: #051322;
    box-shadow: 0 4px 14px rgba(56,189,248,0.28);
  }
  .btn-primary:hover { filter: brightness(1.08); transform: translateY(-1px); }
  .btn-secondary {
    background: rgba(30, 41, 59, 0.72); color: var(--text); border: 1px solid var(--border);
  }
  .btn-secondary:hover { border-color: var(--border-bright); background: rgba(30, 41, 59, 0.95); }
  .spacer { flex: 1; }
  .hint { font-size: 12px; color: var(--muted); }
  .prog-wrap {
    display: none; margin-top: 12px; background: rgba(7, 13, 25, 0.7);
    border: 1px solid var(--border); border-radius: 999px; overflow: hidden; height: 8px;
  }
  .prog-bar {
    height: 100%; width: 0%; border-radius: 999px;
    background: linear-gradient(90deg, #38bdf8, #bae6fd, #818cf8, #38bdf8);
    background-size: 200% 100%;
    animation: shimmer 1.4s linear infinite;
    transition: width .12s ease-out;
  }
  @keyframes shimmer { 0% { background-position: 200% 0; } 100% { background-position: -200% 0; } }
  @keyframes fadeSlideUp {
    from { opacity: 0; transform: translateY(10px) scale(0.985); }
    to { opacity: 1; transform: translateY(0) scale(1); }
  }
  @keyframes bounceArrow {
    0%, 100% { transform: translateY(0); }
    50% { transform: translateY(-9px); }
  }
  .list { display: flex; flex-direction: column; gap: 11px; }
  .item {
    background: var(--glass); border: 1px solid var(--border); border-radius: 16px;
    backdrop-filter: blur(18px); -webkit-backdrop-filter: blur(18px);
    box-shadow: 0 8px 24px rgba(0,0,0,0.22), inset 0 1px 0 rgba(255,255,255,0.06);
    padding: 13px 15px; display: flex; flex-direction: column; gap: 9px;
    animation: fadeSlideUp .28s cubic-bezier(.22,1,.36,1) both;
    transition: transform .2s ease, border-color .2s ease, background .2s ease;
  }
  .item:hover { transform: translateY(-2px); border-color: var(--border-bright); background: var(--glass-hover); }
  .item-head { display: flex; align-items: center; justify-content: space-between; font-size: 12px; color: var(--muted); gap: 8px; }
  .sender-pill {
    display: inline-flex; align-items: center; gap: 5px;
    color: var(--ice); font-weight: 500;
  }
  .item-body { font-size: 14px; line-height: 1.6; word-break: break-word; white-space: pre-wrap; color: #e2e8f0; }
  .file-row { display: flex; align-items: center; gap: 12px; }
  .file-icon-box {
    width: 46px; height: 46px; border-radius: 12px; flex-shrink: 0;
    background: rgba(56, 189, 248, 0.14); border: 1px solid rgba(186,230,253,0.2);
    display: flex; align-items: center; justify-content: center; color: var(--ice);
  }
  .thumb { width: 56px; height: 56px; object-fit: cover; border-radius: 12px; border: 1px solid var(--border); flex-shrink: 0; }
  .file-meta { flex: 1; min-width: 0; }
  .file-name { font-size: 14.5px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .file-size { font-size: 12px; color: var(--muted); margin-top: 3px; }
  .item-foot { display: flex; gap: 8px; justify-content: flex-end; }
  .btn-sm { padding: 6px 12px; font-size: 12.5px; border-radius: 9px; }
  .btn-del { background: transparent; color: var(--danger); border: 1px solid rgba(248,113,113,.28); }
  .btn-del:hover { background: rgba(248,113,113,.12); border-color: var(--danger); }
  .empty {
    text-align: center; color: var(--muted); padding: 56px 16px; font-size: 14px;
    background: var(--glass); border: 1px dashed var(--border); border-radius: 16px;
    backdrop-filter: blur(12px);
  }
  .login-box {
    position: relative; z-index: 2; max-width: 370px; margin: 15vh auto 0;
    background: var(--glass); border: 1px solid var(--border); border-radius: 20px;
    backdrop-filter: blur(20px); -webkit-backdrop-filter: blur(20px);
    box-shadow: 0 20px 50px rgba(0,0,0,0.45), inset 0 1px 0 rgba(255,255,255,0.1);
    padding: 28px 24px; text-align: center; animation: fadeSlideUp .35s ease;
  }
  .login-box input {
    width: 100%; padding: 11px 13px; border-radius: 11px; border: 1px solid var(--border);
    background: rgba(7, 13, 25, 0.7); color: var(--text); font-size: 15px; margin: 16px 0; outline: none;
  }
  .login-box input:focus { border-color: var(--accent); }
  .toast {
    position: fixed; bottom: 26px; left: 50%; transform: translateX(-50%) translateY(8px);
    background: rgba(15, 25, 45, 0.9); color: #fff; padding: 9px 18px; border-radius: 999px;
    backdrop-filter: blur(14px); border: 1px solid var(--border-bright); font-size: 13px;
    opacity: 0; pointer-events: none; transition: all .22s ease; z-index: 120;
    box-shadow: 0 10px 25px rgba(0,0,0,0.35);
  }
  .toast.show { opacity: 1; transform: translateX(-50%) translateY(0); }
  #dropOverlay {
    display: none; position: fixed; inset: 12px; border-radius: 22px;
    background: rgba(7, 13, 25, 0.84); backdrop-filter: blur(14px);
    border: 2px dashed var(--ice); z-index: 99; flex-direction: column;
    align-items: center; justify-content: center; gap: 14px;
    font-size: 18px; font-weight: 700; color: var(--ice);
    box-shadow: inset 0 0 60px rgba(56,189,248,0.18);
  }
  #dropOverlay.show { display: flex; }
  #dropOverlay svg { animation: bounceArrow 1s ease-in-out infinite; }
</style>
</head>
<body>
<canvas id="snowCanvas"></canvas>
<div id="dropOverlay">
  <svg width="48" height="48" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 17V3m0 0l-5 5m5-5l5 5M4 19h16"/></svg>
  <span>松手立即无压缩上传</span>
</div>
<div id="loginView" class="login-box" style="display:none;">
  <img src="/icon.png" width="52" height="52" style="border-radius:13px;" alt="">
  <h2 style="margin:12px 0 4px;font-size:19px;">FrostDrop 霜传</h2>
  <div class="hint">输入访问口令，一次登录长期有效</div>
  <input id="tokenInput" type="password" placeholder="访问口令" onkeydown="if(event.key==='Enter')doLogin()">
  <button class="btn btn-primary" style="width:100%;justify-content:center;" onclick="doLogin()">进入中转站</button>
  <div id="loginErr" style="color:var(--danger);font-size:12px;margin-top:10px;"></div>
</div>

<div id="appView" class="wrap" style="display:none;">
  <header>
    <div class="brand">
      <img src="/icon.png" style="border-radius:7px;" alt="">
      <span>FrostDrop</span>
      <span class="badge">7天自动清理</span>
    </div>
    <div class="header-btns">
      <button class="btn-ghost" id="snowBtn" onclick="toggleSnow()" title="切换雪花特效">❄️ 雪花</button>
      <button class="btn-ghost" onclick="loadItems()">刷新</button>
      <button class="btn-ghost" onclick="doLogout()">退出</button>
    </div>
  </header>

  <div class="composer" id="composer">
    <textarea id="textInput" placeholder="输入或粘贴文字、命令、日志片段（Ctrl+Enter 发送）...也可直接拖拽文件到页面任意位置"></textarea>
    <div class="actions">
      <button class="btn btn-primary" onclick="sendText()">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M22 2L11 13M22 2l-7 20-4-9-9-4 20-7z"/></svg>
        发送文字
      </button>
      <button class="btn btn-secondary" onclick="document.getElementById('fileInput').click()">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 16V4m0 0l-4 4m4-4l4 4M4 20h16"/></svg>
        选文件 / 图片
      </button>
      <input id="fileInput" type="file" multiple style="display:none" onchange="uploadFiles(this.files);this.value=''">
      <span class="spacer"></span>
      <span class="hint" id="statusHint">无压缩直传</span>
    </div>
    <div class="prog-wrap" id="progWrap"><div class="prog-bar" id="progBar"></div></div>
  </div>

  <div class="list" id="list"></div>
</div>
<div class="toast" id="toast"></div>

<script>
let es = null;
let snowOn = localStorage.getItem('cnvhk_snow') !== '0';

(function initSnow() {
  const cvs = document.getElementById('snowCanvas');
  const ctx = cvs.getContext('2d');
  let w = 0, h = 0;
  function resize() { w = cvs.width = window.innerWidth; h = cvs.height = window.innerHeight; }
  resize(); window.addEventListener('resize', resize);
  const flakes = Array.from({length: 26}, () => ({
    x: Math.random() * window.innerWidth,
    y: Math.random() * window.innerHeight,
    r: 1.2 + Math.random() * 2.2,
    vy: 0.35 + Math.random() * 0.65,
    vx: (Math.random() - 0.5) * 0.35,
    a: 0.18 + Math.random() * 0.42
  }));
  function tick() {
    if (snowOn) {
      ctx.clearRect(0, 0, w, h);
      for (const f of flakes) {
        f.y += f.vy; f.x += f.vx;
        if (f.y > h + 4) { f.y = -4; f.x = Math.random() * w; }
        if (f.x > w + 4) f.x = -4; else if (f.x < -4) f.x = w + 4;
        ctx.beginPath();
        ctx.arc(f.x, f.y, f.r, 0, Math.PI * 2);
        ctx.fillStyle = 'rgba(224, 242, 254, ' + f.a + ')';
        ctx.fill();
      }
    }
    requestAnimationFrame(tick);
  }
  const btn = document.getElementById('snowBtn');
  if (btn) btn.classList.toggle('active', snowOn);
  cvs.style.opacity = snowOn ? '1' : '0';
  tick();
})();

function toggleSnow() {
  snowOn = !snowOn;
  localStorage.setItem('cnvhk_snow', snowOn ? '1' : '0');
  document.getElementById('snowCanvas').style.opacity = snowOn ? '1' : '0';
  document.getElementById('snowBtn').classList.toggle('active', snowOn);
}

function toast(msg) {
  const t = document.getElementById('toast');
  t.textContent = msg;
  t.classList.add('show');
  setTimeout(() => t.classList.remove('show'), 1800);
}
function fmtSize(n) {
  if (n < 1024) return n + ' B';
  if (n < 1048576) return (n/1024).toFixed(1) + ' KB';
  if (n < 1073741824) return (n/1048576).toFixed(2) + ' MB';
  return (n/1073741824).toFixed(2) + ' GB';
}
function fmtTime(ts) {
  const d = new Date(ts * 1000);
  return d.toLocaleString('zh-CN', {month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit'});
}
function leftDays(exp) {
  const d = Math.ceil((exp - Date.now()/1000) / 86400);
  return d > 0 ? '剩余 ' + d + ' 天' : '即将清理';
}
function esc(s) {
  return (s||'').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}
function copyText(txt) {
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(txt).then(() => toast('已复制到剪贴板')).catch(() => fallbackCopy(txt));
  } else {
    fallbackCopy(txt);
  }
}
function fallbackCopy(txt) {
  const ta = document.createElement('textarea');
  ta.value = txt; ta.style.position = 'fixed'; ta.style.opacity = '0';
  document.body.appendChild(ta); ta.select();
  try { document.execCommand('copy'); toast('已复制到剪贴板'); } catch(e) { toast('复制失败，请手动长按'); }
  document.body.removeChild(ta);
}
async function doLogin() {
  const token = document.getElementById('tokenInput').value.trim();
  const r = await fetch('/api/login', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({token})});
  if (r.ok) {
    document.getElementById('loginView').style.display = 'none';
    document.getElementById('appView').style.display = 'block';
    loadItems();
    connectSSE();
  } else {
    document.getElementById('loginErr').textContent = '口令不正确';
  }
}
async function doLogout() {
  await fetch('/api/logout', {method:'POST'});
  if (es) es.close();
  location.reload();
}
async function loadItems() {
  const r = await fetch('/api/items');
  if (r.status === 401) {
    document.getElementById('loginView').style.display = 'block';
    document.getElementById('appView').style.display = 'none';
    return;
  }
  document.getElementById('loginView').style.display = 'none';
  document.getElementById('appView').style.display = 'block';
  const items = await r.json();
  const list = document.getElementById('list');
  if (!items || items.length === 0) {
    list.innerHTML = '<div class="empty">中转站空空如也，拖入文件或发送一段文字试试</div>';
    return;
  }
  list.innerHTML = '';
  let idx = 0;
  for (const it of items) {
    const card = document.createElement('div');
    card.className = 'item';
    card.style.animationDelay = Math.min(idx * 30, 240) + 'ms';
    idx++;
    const head = '<div class="item-head"><span class="sender-pill">' + esc(it.sender || 'Web') + ' · ' + fmtTime(it.created_at) + '</span><span>' + leftDays(it.expires_at) + '</span></div>';
    if (it.type === 'text') {
      card.innerHTML = head + '<div class="item-body">' + esc(it.text) + '</div>' +
        '<div class="item-foot"><button class="btn btn-sm btn-secondary" data-copy>复制文字</button><button class="btn btn-sm btn-del" data-del>删除</button></div>';
      card.querySelector('[data-copy]').onclick = () => copyText(it.text);
    } else {
      const isImg = (it.mime || '').startsWith('image/');
      const thumb = isImg
        ? '<img class="thumb" src="/api/file/' + encodeURIComponent(it.id) + '?preview=1" loading="lazy">'
        : '<div class="file-icon-box"><svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6"/></svg></div>';
      card.innerHTML = head +
        '<div class="file-row">' + thumb +
        '<div class="file-meta"><div class="file-name">' + esc(it.filename) + '</div><div class="file-size">' + fmtSize(it.size) + '</div></div></div>' +
        '<div class="item-foot"><a class="btn btn-sm btn-primary" href="/api/file/' + encodeURIComponent(it.id) + '">直接下载</a><button class="btn btn-sm btn-del" data-del>删除</button></div>';
    }
    card.querySelector('[data-del]').onclick = async () => {
      await fetch('/api/items/' + encodeURIComponent(it.id), {method:'DELETE'});
      loadItems();
    };
    list.appendChild(card);
  }
}
async function sendText() {
  const el = document.getElementById('textInput');
  const text = el.value;
  if (!text.trim()) return;
  const sender = /Mobile|Android|iPhone|iPad/i.test(navigator.userAgent) ? '手机/平板' : '网页端';
  const r = await fetch('/api/text', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({text, sender})});
  if (r.ok) { el.value = ''; toast('已发送'); loadItems(); }
}
function uploadFiles(files) {
  if (!files || !files.length) return;
  const fd = new FormData();
  for (const f of files) fd.append('file', f);
  const sender = /Mobile|Android|iPhone|iPad/i.test(navigator.userAgent) ? '手机/平板' : '网页端';
  const xhr = new XMLHttpRequest();
  const pw = document.getElementById('progWrap');
  const pb = document.getElementById('progBar');
  const sh = document.getElementById('statusHint');
  const start = Date.now();
  pw.style.display = 'block'; pb.style.width = '0%';
  xhr.open('POST', '/api/upload');
  xhr.setRequestHeader('X-Sender', sender);
  xhr.upload.onprogress = e => {
    if (e.lengthComputable) {
      const pct = Math.round(e.loaded * 100 / e.total);
      const sec = Math.max(0.1, (Date.now() - start) / 1000);
      const spd = fmtSize(e.loaded / sec) + '/s';
      pb.style.width = pct + '%';
      sh.textContent = '上传中 ' + pct + '% · ' + spd;
    }
  };
  xhr.onload = () => {
    pw.style.display = 'none';
    sh.textContent = '无压缩直传';
    if (xhr.status === 200) { toast('上传成功'); loadItems(); }
    else { toast('上传失败: ' + xhr.status); }
  };
  xhr.onerror = () => { pw.style.display = 'none'; sh.textContent = '无压缩直传'; toast('网络错误'); };
  xhr.send(fd);
}
function connectSSE() {
  if (es) es.close();
  es = new EventSource('/api/events');
  es.addEventListener('update', () => loadItems());
}
document.getElementById('textInput').addEventListener('keydown', e => {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) sendText();
});
let dragCounter = 0;
window.addEventListener('dragenter', e => { e.preventDefault(); dragCounter++; document.getElementById('dropOverlay').classList.add('show'); });
window.addEventListener('dragleave', e => { e.preventDefault(); dragCounter--; if (dragCounter <= 0) { dragCounter = 0; document.getElementById('dropOverlay').classList.remove('show'); }});
window.addEventListener('dragover', e => e.preventDefault());
window.addEventListener('drop', e => {
  e.preventDefault(); dragCounter = 0;
  document.getElementById('dropOverlay').classList.remove('show');
  if (e.dataTransfer && e.dataTransfer.files.length) uploadFiles(e.dataTransfer.files);
});
loadItems().then(() => { if (document.getElementById('appView').style.display !== 'none') connectSSE(); });
</script>
</body>
</html>`
