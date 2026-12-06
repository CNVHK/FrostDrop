using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.IO;
using System.Net;
using System.Net.Http;
using System.Net.Http.Headers;
using System.Text.Json;
using System.Threading.Tasks;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using System.Windows.Media.Animation;
using System.Windows.Shapes;
using System.Windows.Threading;
using Microsoft.Win32;
using WinForms = System.Windows.Forms;
using MediaColor = System.Windows.Media.Color;
using IOPath = System.IO.Path;

namespace CnvhkDrop
{
    public class AppConfig
    {
        public string serverUrl { get; set; } = "https://drop.example.com";
        public string token { get; set; } = "";
        public string downloadDir { get; set; } = "";
    }

    public class DropItem
    {
        public string id { get; set; } = "";
        public string? code { get; set; }
        public string type { get; set; } = "";
        public string? text { get; set; }
        public string? filename { get; set; }
        public long size { get; set; }
        public string? mime { get; set; }
        public string? sender { get; set; }
        public long created_at { get; set; }
        public long expires_at { get; set; }
    }

    public sealed class ProgressStreamContent : HttpContent
    {
        private readonly Stream _stream;
        private readonly long _total;
        private readonly Action<long, long> _onProgress;

        public ProgressStreamContent(Stream stream, long total, Action<long, long> onProgress)
        {
            _stream = stream;
            _total = total;
            _onProgress = onProgress;
        }

        protected override async Task SerializeToStreamAsync(Stream stream, TransportContext? context)
        {
            byte[] buffer = new byte[65536];
            long sent = 0;
            int read;
            while ((read = await _stream.ReadAsync(buffer, 0, buffer.Length).ConfigureAwait(false)) > 0)
            {
                await stream.WriteAsync(buffer, 0, read).ConfigureAwait(false);
                sent += read;
                _onProgress(sent, _total);
            }
        }

        protected override bool TryComputeLength(out long length)
        {
            length = _total;
            return true;
        }
    }

    public sealed class WinterColorTable : WinForms.ProfessionalColorTable
    {
        public override System.Drawing.Color ToolStripDropDownBackground => System.Drawing.Color.FromArgb(15, 23, 42);
        public override System.Drawing.Color MenuBorder => System.Drawing.Color.FromArgb(36, 52, 79);
        public override System.Drawing.Color MenuItemBorder => System.Drawing.Color.FromArgb(56, 189, 248);
        public override System.Drawing.Color MenuItemSelected => System.Drawing.Color.FromArgb(30, 46, 74);
        public override System.Drawing.Color MenuItemSelectedGradientBegin => System.Drawing.Color.FromArgb(30, 46, 74);
        public override System.Drawing.Color MenuItemSelectedGradientEnd => System.Drawing.Color.FromArgb(30, 46, 74);
        public override System.Drawing.Color ImageMarginGradientBegin => System.Drawing.Color.FromArgb(15, 23, 42);
        public override System.Drawing.Color ImageMarginGradientMiddle => System.Drawing.Color.FromArgb(15, 23, 42);
        public override System.Drawing.Color ImageMarginGradientEnd => System.Drawing.Color.FromArgb(15, 23, 42);
        public override System.Drawing.Color SeparatorDark => System.Drawing.Color.FromArgb(36, 52, 79);
        public override System.Drawing.Color SeparatorLight => System.Drawing.Color.FromArgb(36, 52, 79);
    }

    public sealed class WinterDarkRenderer : WinForms.ToolStripProfessionalRenderer
    {
        public WinterDarkRenderer() : base(new WinterColorTable()) { RoundedEdges = true; }

        protected override void OnRenderMenuItemBackground(WinForms.ToolStripItemRenderEventArgs e)
        {
            if (!e.Item.Selected)
            {
                base.OnRenderMenuItemBackground(e);
                return;
            }
            var g = e.Graphics;
            g.SmoothingMode = SmoothingMode.AntiAlias;
            var rect = new System.Drawing.Rectangle(4, 1, e.Item.Width - 8, e.Item.Height - 2);
            using var brush = new SolidBrush(System.Drawing.Color.FromArgb(30, 46, 74));
            using var path = new GraphicsPath();
            int r = 6;
            path.AddArc(rect.X, rect.Y, r * 2, r * 2, 180, 90);
            path.AddArc(rect.Right - r * 2, rect.Y, r * 2, r * 2, 270, 90);
            path.AddArc(rect.Right - r * 2, rect.Bottom - r * 2, r * 2, r * 2, 0, 90);
            path.AddArc(rect.X, rect.Bottom - r * 2, r * 2, r * 2, 90, 90);
            path.CloseFigure();
            g.FillPath(brush, path);
        }

        protected override void OnRenderItemText(WinForms.ToolStripItemTextRenderEventArgs e)
        {
            e.TextColor = System.Drawing.Color.FromArgb(226, 232, 240);
            base.OnRenderItemText(e);
        }

        protected override void OnRenderItemCheck(WinForms.ToolStripItemImageRenderEventArgs e)
        {
            var g = e.Graphics;
            g.SmoothingMode = SmoothingMode.AntiAlias;
            using var pen = new System.Drawing.Pen(System.Drawing.Color.FromArgb(56, 189, 248), 2f)
            {
                StartCap = LineCap.Round,
                EndCap = LineCap.Round,
                LineJoin = LineJoin.Round
            };
            int x = e.ImageRectangle.Left + 3;
            int y = e.ImageRectangle.Top + 7;
            g.DrawLines(pen, new[] { new System.Drawing.Point(x, y), new System.Drawing.Point(x + 4, y + 4), new System.Drawing.Point(x + 10, y - 3) });
        }

        protected override void OnRenderSeparator(WinForms.ToolStripSeparatorRenderEventArgs e)
        {
            using var pen = new System.Drawing.Pen(System.Drawing.Color.FromArgb(36, 52, 79));
            int y = e.Item.Height / 2;
            e.Graphics.DrawLine(pen, 8, y, e.Item.Width - 8, y);
        }
    }

    public partial class MainWindow : Window
    {
        private sealed class Flake
        {
            public Ellipse Shape = null!;
            public double X, Y, Vy, Vx;
        }

        private readonly AppConfig _cfg;
        private readonly HttpClient _http;
        private readonly DispatcherTimer _pollTimer;
        private readonly DispatcherTimer _idleTimer;
        private readonly DispatcherTimer _snowTimer;
        private readonly List<Flake> _flakes = new();
        private readonly Random _rng = new();

        private WinForms.NotifyIcon? _tray;
        private WinForms.ToolStripMenuItem? _autoStartMenuItem;
        private WinForms.ToolStripMenuItem? _edgeHideMenuItem;
        private WinForms.ToolStripMenuItem? _snowMenuItem;

        private bool _expanded;
        private bool _uploading;
        private bool _edgeHideEnabled = true;
        private bool _snowEnabled = true;
        private bool _isTucked;
        private double _anchorLeft;
        private double _savedPillLeft;
        private double _savedPillTop;
        private bool _draggedWhileExpanded;

        private const double PillW = 256.0;
        private const double PillH = 72.0;
        private const double CardW = 404.0;
        private const double CardH = 556.0;
        private const double VisibleEdgeSlice = 72.0;

        public MainWindow()
        {
            InitializeComponent();
            _cfg = LoadConfig();

            var handler = new SocketsHttpHandler
            {
                UseProxy = false,
                PooledConnectionLifetime = TimeSpan.FromMinutes(5)
            };
            _http = new HttpClient(handler) { Timeout = TimeSpan.FromMinutes(30) };
            _http.DefaultRequestHeaders.Add("X-Token", _cfg.token ?? "");
            _http.DefaultRequestHeaders.Add("X-Sender", "Windows");

            Width = PillW;
            Height = PillH;
            var wa = SystemParameters.WorkArea;
            Left = wa.Right - Width - 8;
            Top = wa.Bottom - Height - 64;
            _anchorLeft = Left;

            DragEnter += MainWindow_DragEnter;
            DragLeave += MainWindow_DragLeave;
            DragOver += (s, e) => { e.Effects = e.Data.GetDataPresent(System.Windows.DataFormats.FileDrop) ? System.Windows.DragDropEffects.Copy : System.Windows.DragDropEffects.None; e.Handled = true; };
            Drop += MainWindow_Drop;

            MouseEnter += (s, e) => WakeFromIdle();
            MouseLeave += (s, e) => ScheduleIdleHide();

            _pollTimer = new DispatcherTimer { Interval = TimeSpan.FromSeconds(5) };
            _pollTimer.Tick += async (s, e) => { if (_expanded && IsVisible) await RefreshListAsync(); };

            _idleTimer = new DispatcherTimer { Interval = TimeSpan.FromSeconds(2.5) };
            _idleTimer.Tick += (s, e) => { _idleTimer.Stop(); EnterIdleHide(); };

            InitSnow();
            _snowTimer = new DispatcherTimer { Interval = TimeSpan.FromMilliseconds(45) };
            _snowTimer.Tick += SnowTick;
            _snowTimer.Start();

            InitTray();
            ScheduleIdleHide();
        }

        private void InitSnow()
        {
            for (int i = 0; i < 16; i++)
            {
                double sz = 1.6 + _rng.NextDouble() * 2.2;
                var el = new Ellipse
                {
                    Width = sz,
                    Height = sz,
                    Fill = new SolidColorBrush(MediaColor.FromArgb((byte)(40 + _rng.Next(65)), 224, 242, 254))
                };
                var f = new Flake
                {
                    Shape = el,
                    X = _rng.NextDouble() * 400,
                    Y = _rng.NextDouble() * 540,
                    Vy = 0.45 + _rng.NextDouble() * 0.65,
                    Vx = (_rng.NextDouble() - 0.5) * 0.35
                };
                Canvas.SetLeft(el, f.X);
                Canvas.SetTop(el, f.Y);
                SnowCanvas.Children.Add(el);
                _flakes.Add(f);
            }
        }

        private void SnowTick(object? sender, EventArgs e)
        {
            if (!_snowEnabled || !IsVisible) return;
            double w = Math.Max(220, ShellBorder.ActualWidth);
            double h = Math.Max(52, ShellBorder.ActualHeight);
            foreach (var f in _flakes)
            {
                f.Y += f.Vy;
                f.X += f.Vx;
                if (f.Y > h + 4) { f.Y = -4; f.X = _rng.NextDouble() * w; }
                if (f.X > w + 4) f.X = -4;
                else if (f.X < -4) f.X = w + 4;
                Canvas.SetLeft(f.Shape, f.X);
                Canvas.SetTop(f.Shape, f.Y);
            }
        }

        private static AppConfig LoadConfig()
        {
            string cfgPath = IOPath.Combine(AppContext.BaseDirectory, "config.json");
            AppConfig? cfg = null;
            if (File.Exists(cfgPath))
            {
                try { cfg = JsonSerializer.Deserialize<AppConfig>(File.ReadAllText(cfgPath)); } catch { }
            }
            cfg ??= new AppConfig();
            if (string.IsNullOrWhiteSpace(cfg.serverUrl)) cfg.serverUrl = "https://drop.example.com";
            cfg.serverUrl = cfg.serverUrl.TrimEnd('/');
            if (string.IsNullOrWhiteSpace(cfg.downloadDir))
            {
                cfg.downloadDir = IOPath.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), "Downloads");
            }
            Directory.CreateDirectory(cfg.downloadDir);
            return cfg;
        }

        private void InitTray()
        {
            var menu = new WinForms.ContextMenuStrip
            {
                Renderer = new WinterDarkRenderer(),
                ShowImageMargin = true,
                Font = new Font("Microsoft YaHei UI", 9.5f),
                BackColor = System.Drawing.Color.FromArgb(15, 23, 42),
                ForeColor = System.Drawing.Color.FromArgb(226, 232, 240)
            };

            menu.Items.Add("显示 / 隐藏悬浮窗", null, (s, e) => ToggleVisibility());
            menu.Items.Add("一键发送剪贴板", null, async (s, e) => await SendClipboardAsync());
            menu.Items.Add("打开网页版", null, (s, e) => Process.Start(new ProcessStartInfo(_cfg.serverUrl) { UseShellExecute = true }));
            menu.Items.Add("打开下载目录", null, (s, e) => Process.Start(new ProcessStartInfo(_cfg.downloadDir) { UseShellExecute = true }));
            menu.Items.Add(new WinForms.ToolStripSeparator());

            _edgeHideMenuItem = new WinForms.ToolStripMenuItem("贴边自动隐藏") { Checked = _edgeHideEnabled };
            _edgeHideMenuItem.Click += (s, e) =>
            {
                _edgeHideEnabled = !_edgeHideEnabled;
                _edgeHideMenuItem.Checked = _edgeHideEnabled;
                if (!_edgeHideEnabled) WakeFromIdle(); else ScheduleIdleHide();
            };
            menu.Items.Add(_edgeHideMenuItem);

            _snowMenuItem = new WinForms.ToolStripMenuItem("冬日雪花效果") { Checked = _snowEnabled };
            _snowMenuItem.Click += (s, e) =>
            {
                _snowEnabled = !_snowEnabled;
                _snowMenuItem.Checked = _snowEnabled;
                SnowCanvas.Visibility = _snowEnabled ? Visibility.Visible : Visibility.Collapsed;
            };
            menu.Items.Add(_snowMenuItem);

            _autoStartMenuItem = new WinForms.ToolStripMenuItem("开机自启") { Checked = IsAutoStartEnabled() };
            _autoStartMenuItem.Click += (s, e) => ToggleAutoStart();
            menu.Items.Add(_autoStartMenuItem);

            menu.Items.Add(new WinForms.ToolStripSeparator());
            menu.Items.Add("退出", null, (s, e) =>
            {
                if (_tray != null) _tray.Visible = false;
                _tray?.Dispose();
                System.Windows.Application.Current.Shutdown();
            });

            _tray = new WinForms.NotifyIcon
            {
                Icon = LoadTrayIcon(),
                Text = "FrostDrop 霜传",
                Visible = true,
                ContextMenuStrip = menu
            };
            _tray.MouseClick += (s, e) => { if (e.Button == WinForms.MouseButtons.Left) ToggleVisibility(); };
        }

        private static Icon LoadTrayIcon()
        {
            try
            {
                var info = System.Windows.Application.GetResourceStream(new Uri("pack://application:,,,/Assets/app.ico"));
                if (info != null)
                {
                    using var s = info.Stream;
                    return new Icon(s, new System.Drawing.Size(32, 32));
                }
            }
            catch { }
            return CreateTrayIcon();
        }

        private static Icon CreateTrayIcon()
        {
            using var bmp = new Bitmap(32, 32);
            using var g = Graphics.FromImage(bmp);
            g.SmoothingMode = SmoothingMode.AntiAlias;
            g.Clear(System.Drawing.Color.Transparent);

            using var bgBrush = new SolidBrush(System.Drawing.Color.FromArgb(15, 25, 45));
            using var path = new GraphicsPath();
            int r = 8;
            path.AddArc(1, 1, r * 2, r * 2, 180, 90);
            path.AddArc(31 - r * 2, 1, r * 2, r * 2, 270, 90);
            path.AddArc(31 - r * 2, 31 - r * 2, r * 2, r * 2, 0, 90);
            path.AddArc(1, 31 - r * 2, r * 2, r * 2, 90, 90);
            path.CloseFigure();
            g.FillPath(bgBrush, path);

            using var pen = new System.Drawing.Pen(System.Drawing.Color.FromArgb(56, 189, 248), 2.8f)
            {
                StartCap = LineCap.Round,
                EndCap = LineCap.Round,
                LineJoin = LineJoin.Round
            };
            g.DrawLine(pen, 16, 22, 16, 10);
            g.DrawLine(pen, 10, 15, 16, 9);
            g.DrawLine(pen, 22, 15, 16, 9);

            return System.Drawing.Icon.FromHandle(bmp.GetHicon());
        }

        private void AnimateProp(DependencyProperty prop, double to, int ms = 220)
        {
            var anim = new DoubleAnimation(to, TimeSpan.FromMilliseconds(ms))
            {
                EasingFunction = new CubicEase { EasingMode = EasingMode.EaseOut }
            };
            BeginAnimation(prop, anim, HandoffBehavior.SnapshotAndReplace);
        }

        private void WakeFromIdle()
        {
            _idleTimer.Stop();
            AnimateProp(OpacityProperty, 1.0, 180);
            if (_isTucked)
            {
                _isTucked = false;
                AnimateProp(LeftProperty, _anchorLeft, 220);
            }
        }

        private void ScheduleIdleHide()
        {
            if (_expanded || _uploading || IsMouseOver) return;
            _idleTimer.Stop();
            _idleTimer.Start();
        }

        private void EnterIdleHide()
        {
            if (_expanded || _uploading || IsMouseOver) return;
            AnimateProp(OpacityProperty, 0.42, 320);

            if (_edgeHideEnabled)
            {
                var wa = SystemParameters.WorkArea;
                double curLeft = Left;
                _anchorLeft = curLeft;
                if (wa.Right - (curLeft + Width) < 56)
                {
                    _isTucked = true;
                    AnimateProp(LeftProperty, wa.Right - VisibleEdgeSlice, 280);
                }
                else if (curLeft - wa.Left < 56)
                {
                    _isTucked = true;
                    AnimateProp(LeftProperty, wa.Left - Width + VisibleEdgeSlice, 280);
                }
            }
        }

        private void ToggleVisibility()
        {
            if (IsVisible) Hide();
            else
            {
                Show();
                Activate();
                WakeFromIdle();
                if (_expanded) _ = RefreshListAsync();
            }
        }

        private void Header_MouseLeftButtonDown(object sender, MouseButtonEventArgs e)
        {
            if (e.ButtonState == MouseButtonState.Pressed)
            {
                WakeFromIdle();
                DragMove();
                if (_expanded)
                {
                    _draggedWhileExpanded = true;
                }
                else
                {
                    _anchorLeft = Left;
                }
            }
        }

        private async void ExpandBtn_Click(object sender, RoutedEventArgs e)
        {
            _expanded = !_expanded;
            var ease = new CubicEase { EasingMode = EasingMode.EaseOut };
            if (_expanded)
            {
                _savedPillLeft = _isTucked ? _anchorLeft : Left;
                _savedPillTop = Top;
                _draggedWhileExpanded = false;
                WakeFromIdle();
                ShellBorder.CornerRadius = new CornerRadius(18);
                DragOverlay.CornerRadius = new CornerRadius(18);
                DrawerPanel.Visibility = Visibility.Visible;
                AnimateProp(WidthProperty, CardW, 220);
                AnimateProp(HeightProperty, CardH, 220);
                ExpandChevronRotate.BeginAnimation(RotateTransform.AngleProperty, new DoubleAnimation(180, TimeSpan.FromMilliseconds(220)) { EasingFunction = ease });
                KeepOnScreen(CardW, CardH);
                _pollTimer.Start();
                await RefreshListAsync();
            }
            else
            {
                _pollTimer.Stop();
                DrawerPanel.Visibility = Visibility.Collapsed;
                ShellBorder.CornerRadius = new CornerRadius(26);
                DragOverlay.CornerRadius = new CornerRadius(26);
                AnimateProp(WidthProperty, PillW, 220);
                AnimateProp(HeightProperty, PillH, 220);
                if (!_draggedWhileExpanded)
                {
                    AnimateProp(LeftProperty, _savedPillLeft, 220);
                    AnimateProp(TopProperty, _savedPillTop, 220);
                    _anchorLeft = _savedPillLeft;
                }
                ExpandChevronRotate.BeginAnimation(RotateTransform.AngleProperty, new DoubleAnimation(0, TimeSpan.FromMilliseconds(220)) { EasingFunction = ease });
                ScheduleIdleHide();
            }
        }

        private void HideBtn_Click(object sender, RoutedEventArgs e) => Hide();

        private void KeepOnScreen(double targetW, double targetH)
        {
            var wa = SystemParameters.WorkArea;
            if (Left + targetW > wa.Right) AnimateProp(LeftProperty, wa.Right - targetW - 12, 220);
            if (Top + targetH > wa.Bottom) AnimateProp(TopProperty, wa.Bottom - targetH - 12, 220);
            if (Left < wa.Left) AnimateProp(LeftProperty, wa.Left + 12, 220);
            if (Top < wa.Top) AnimateProp(TopProperty, wa.Top + 12, 220);
        }

        private void SetStatus(string msg, string hexColor = "#94A3B8", string dotColor = "#34D399")
        {
            Dispatcher.Invoke(() =>
            {
                StatusText.Text = msg;
                StatusText.Foreground = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString(hexColor));
                StatusDot.Fill = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString(dotColor));
            });
        }

        private void StartUploadVisuals()
        {
            _uploading = true;
            WakeFromIdle();
            ((Storyboard)FindResource("UploadPulseStory")).Begin();
            UploadProgressBar.Visibility = Visibility.Visible;
            UploadProgressBar.Width = 0;
        }

        private void StopUploadVisuals()
        {
            _uploading = false;
            ((Storyboard)FindResource("UploadPulseStory")).Stop();
            StatusDotScale.ScaleX = 1.0;
            StatusDotScale.ScaleY = 1.0;
            UploadProgressBar.Visibility = Visibility.Collapsed;
            ScheduleIdleHide();
        }

        private void MainWindow_DragEnter(object sender, System.Windows.DragEventArgs e)
        {
            if (e.Data.GetDataPresent(System.Windows.DataFormats.FileDrop))
            {
                e.Effects = System.Windows.DragDropEffects.Copy;
                WakeFromIdle();
                ShellBorder.BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#7DD3FC"));
                HeaderGrid.Visibility = Visibility.Hidden;
                if (_expanded) DrawerPanel.Opacity = 0.15;
                DragOverlay.Visibility = Visibility.Visible;
                DragOverlay.BeginAnimation(OpacityProperty, new DoubleAnimation(1.0, TimeSpan.FromMilliseconds(140)));
                ((Storyboard)FindResource("DropBounceStory")).Begin();
            }
        }

        private void MainWindow_DragLeave(object sender, System.Windows.DragEventArgs e)
        {
            ShellBorder.BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#38BAE6FD"));
            ((Storyboard)FindResource("DropBounceStory")).Stop();
            DragOverlay.Visibility = Visibility.Collapsed;
            DragOverlay.Opacity = 0;
            HeaderGrid.Visibility = Visibility.Visible;
            DrawerPanel.Opacity = 1.0;
            SetStatus("拖入文件即传");
            ScheduleIdleHide();
        }

        private async void MainWindow_Drop(object sender, System.Windows.DragEventArgs e)
        {
            ShellBorder.BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#38BAE6FD"));
            ((Storyboard)FindResource("DropBounceStory")).Stop();
            DragOverlay.Visibility = Visibility.Collapsed;
            DragOverlay.Opacity = 0;
            HeaderGrid.Visibility = Visibility.Visible;
            DrawerPanel.Opacity = 1.0;
            if (e.Data.GetData(System.Windows.DataFormats.FileDrop) is string[] files && files.Length > 0)
            {
                await UploadFilesAsync(files);
            }
        }

        private async void ClipboardBtn_Click(object sender, RoutedEventArgs e) => await SendClipboardAsync();
        private async void RefreshBtn_Click(object sender, RoutedEventArgs e) => await RefreshListAsync();
        private async void SendTextBtn_Click(object sender, RoutedEventArgs e) => await SendComposerTextAsync();

        private async void PickFileBtn_Click(object sender, RoutedEventArgs e)
        {
            var dlg = new Microsoft.Win32.OpenFileDialog { Multiselect = true };
            if (dlg.ShowDialog() == true && dlg.FileNames.Length > 0)
            {
                await UploadFilesAsync(dlg.FileNames);
            }
        }

        private async void ComposerBox_PreviewKeyDown(object sender, System.Windows.Input.KeyEventArgs e)
        {
            if (e.Key == Key.Enter && (Keyboard.Modifiers & ModifierKeys.Shift) == 0)
            {
                e.Handled = true;
                await SendComposerTextAsync();
            }
        }

        private void ComposerBox_TextChanged(object sender, TextChangedEventArgs e)
        {
            ComposerPlaceholder.Visibility = string.IsNullOrEmpty(ComposerBox.Text) ? Visibility.Visible : Visibility.Collapsed;
        }

        private async Task SendComposerTextAsync()
        {
            string txt = ComposerBox.Text;
            if (string.IsNullOrWhiteSpace(txt)) return;
            ComposerBox.IsEnabled = false;
            bool ok = await PostTextAsync(txt);
            ComposerBox.IsEnabled = true;
            if (ok) ComposerBox.Clear();
        }

        private async Task SendClipboardAsync()
        {
            try
            {
                if (System.Windows.Clipboard.ContainsFileDropList())
                {
                    var sc = System.Windows.Clipboard.GetFileDropList();
                    var arr = new string[sc.Count];
                    sc.CopyTo(arr, 0);
                    await UploadFilesAsync(arr);
                }
                else if (System.Windows.Clipboard.ContainsImage())
                {
                    using var bmp = System.Windows.Forms.Clipboard.GetImage();
                    if (bmp != null)
                    {
                        string tmp = IOPath.Combine(IOPath.GetTempPath(), $"clip_{DateTime.Now:yyyyMMdd_HHmmss}.png");
                        bmp.Save(tmp, ImageFormat.Png);
                        await UploadFilesAsync(new[] { tmp });
                        try { File.Delete(tmp); } catch { }
                    }
                }
                else if (System.Windows.Clipboard.ContainsText())
                {
                    string txt = System.Windows.Clipboard.GetText();
                    if (!string.IsNullOrWhiteSpace(txt)) await PostTextAsync(txt);
                }
                else
                {
                    SetStatus("剪贴板为空", "#F87171", "#F87171");
                }
            }
            catch
            {
                SetStatus("发送失败", "#F87171", "#F87171");
            }
        }

        private async Task<bool> PostTextAsync(string txt)
        {
            try
            {
                SetStatus("发送文字...", "#38BDF8", "#38BDF8");
                string json = JsonSerializer.Serialize(new { text = txt, sender = "Windows" });
                using var content = new StringContent(json, System.Text.Encoding.UTF8, "application/json");
                var resp = await _http.PostAsync($"{_cfg.serverUrl}/api/text", content);
                if (resp.IsSuccessStatusCode)
                {
                    SetStatus("已发送 ✓", "#4ADE80", "#34D399");
                    if (_expanded) await RefreshListAsync();
                    return true;
                }
                SetStatus($"失败: {(int)resp.StatusCode}", "#F87171", "#F87171");
            }
            catch
            {
                SetStatus("网络异常", "#F87171", "#F87171");
            }
            return false;
        }

        private async Task UploadFilesAsync(string[] paths)
        {
            var files = new List<string>();
            foreach (string p in paths)
            {
                if (File.Exists(p)) files.Add(p);
            }
            if (files.Count == 0)
            {
                SetStatus("暂不支持文件夹", "#F87171", "#F87171");
                return;
            }

            try
            {
                StartUploadVisuals();
                SetStatus("准备上传...", "#7DD3FC", "#38BDF8");

                long totalAll = 0;
                foreach (var f in files) totalAll += new FileInfo(f).Length;
                long sentAcc = 0;
                var sw = Stopwatch.StartNew();
                long lastUiTick = 0;

                using var form = new MultipartFormDataContent();
                var streams = new List<FileStream>();
                try
                {
                    foreach (string f in files)
                    {
                        var fs = new FileStream(f, FileMode.Open, FileAccess.Read, FileShare.Read);
                        streams.Add(fs);
                        long fileLen = fs.Length;
                        long baseSent = sentAcc;
                        var psc = new ProgressStreamContent(fs, fileLen, (sent, _) =>
                        {
                            long nowMs = sw.ElapsedMilliseconds;
                            if (nowMs - lastUiTick < 120 && sent < fileLen) return;
                            lastUiTick = nowMs;

                            long curTotal = baseSent + sent;
                            double pct = totalAll > 0 ? Math.Min(1.0, (double)curTotal / totalAll) : 1.0;
                            double sec = Math.Max(0.1, nowMs / 1000.0);
                            string speedStr = FormatSize((long)(curTotal / sec)) + "/s";
                            Dispatcher.BeginInvoke(() =>
                            {
                                double maxW = Math.Max(40, ShellBorder.ActualWidth - 36);
                                UploadProgressBar.Width = maxW * pct;
                                StatusText.Text = $"上传 {(int)(pct * 100)}% · {speedStr}";
                            });
                        });
                        psc.Headers.ContentType = new MediaTypeHeaderValue("application/octet-stream");
                        form.Add(psc, "file", IOPath.GetFileName(f));
                        sentAcc += fileLen;
                    }

                    var resp = await _http.PostAsync($"{_cfg.serverUrl}/api/upload", form);
                    if (resp.IsSuccessStatusCode)
                    {
                        SetStatus("已上传 ✓", "#4ADE80", "#34D399");
                        if (_expanded) await RefreshListAsync();
                    }
                    else
                    {
                        SetStatus($"失败: {(int)resp.StatusCode}", "#F87171", "#F87171");
                    }
                }
                finally
                {
                    foreach (var s in streams) s.Dispose();
                    StopUploadVisuals();
                }
            }
            catch
            {
                StopUploadVisuals();
                SetStatus("上传出错", "#F87171", "#F87171");
            }
        }

        private async Task RefreshListAsync()
        {
            try
            {
                var resp = await _http.GetAsync($"{_cfg.serverUrl}/api/items");
                if (!resp.IsSuccessStatusCode) return;
                string body = await resp.Content.ReadAsStringAsync();
                var items = JsonSerializer.Deserialize<List<DropItem>>(body) ?? new List<DropItem>();
                RenderList(items);
            }
            catch { }
        }

        private void RenderList(List<DropItem> items)
        {
            ItemsStack.Children.Clear();
            if (items.Count == 0)
            {
                ItemsStack.Children.Add(new TextBlock
                {
                    Text = "中转站暂无内容，拖入文件或发送文字试试",
                    Foreground = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#64748B")),
                    FontSize = 12,
                    HorizontalAlignment = System.Windows.HorizontalAlignment.Center,
                    Margin = new Thickness(0, 48, 0, 0)
                });
                return;
            }

            foreach (var it in items)
            {
                ItemsStack.Children.Add(BuildItemCard(it));
            }
        }

        private UIElement BuildItemCard(DropItem it)
        {
            bool isText = it.type == "text";
            var card = new Border
            {
                Background = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#B3131E34")),
                BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#1FBAE6FD")),
                BorderThickness = new Thickness(1),
                CornerRadius = new CornerRadius(13),
                Padding = new Thickness(10, 9, 8, 9),
                Margin = new Thickness(0, 0, 0, 7),
                Cursor = System.Windows.Input.Cursors.Hand
            };

            card.MouseEnter += (s, e) =>
            {
                card.Background = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#CC1B2B49"));
                card.BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#667DD3FC"));
            };
            card.MouseLeave += (s, e) =>
            {
                card.Background = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#B3131E34"));
                card.BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#1FBAE6FD"));
            };

            var grid = new Grid();
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

            var badge = new Border
            {
                Width = 34,
                Height = 34,
                CornerRadius = new CornerRadius(10),
                Background = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString(isText ? "#24818CF8" : "#2438BDF8")),
                Margin = new Thickness(0, 0, 10, 0),
                VerticalAlignment = VerticalAlignment.Center
            };
            badge.Child = new System.Windows.Shapes.Path
            {
                Width = 15,
                Height = 15,
                Stretch = Stretch.Uniform,
                Stroke = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString(isText ? "#A5B4FC" : "#7DD3FC")),
                StrokeThickness = 1.8,
                StrokeStartLineCap = PenLineCap.Round,
                StrokeEndLineCap = PenLineCap.Round,
                StrokeLineJoin = PenLineJoin.Round,
                Data = Geometry.Parse(isText
                    ? "M4 6h16M4 12h16M4 18h10"
                    : "M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z M14 2v6h6")
            };
            Grid.SetColumn(badge, 0);

            string rawTitle = isText ? (it.text ?? "").Replace("\r", " ").Replace("\n", " ") : (it.filename ?? "file");
            long daysLeft = Math.Max(1, (long)Math.Ceiling((it.expires_at - DateTimeOffset.UtcNow.ToUnixTimeSeconds()) / 86400.0));
            string sub = isText
                ? $"{it.sender ?? "Web"} · 剩余 {daysLeft} 天 · 点击复制"
                : $"{it.sender ?? "Web"} · {FormatSize(it.size)} · 剩余 {daysLeft} 天";

            var info = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 0, 6, 0) };
            info.Children.Add(new TextBlock
            {
                Text = rawTitle,
                Foreground = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#F1F5F9")),
                FontSize = 12.5,
                FontWeight = FontWeights.Medium,
                TextTrimming = TextTrimming.CharacterEllipsis
            });
            info.Children.Add(new TextBlock
            {
                Text = sub,
                Foreground = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#64748B")),
                FontSize = 10.5,
                Margin = new Thickness(0, 2, 0, 0),
                TextTrimming = TextTrimming.CharacterEllipsis
            });
            Grid.SetColumn(info, 1);

            var rightPanel = new StackPanel
            {
                Orientation = System.Windows.Controls.Orientation.Horizontal,
                VerticalAlignment = VerticalAlignment.Center
            };

            if (!string.IsNullOrEmpty(it.code))
            {
                var codePill = new Border
                {
                    Background = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#2238BDF8")),
                    BorderBrush = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#447DD3FC")),
                    BorderThickness = new Thickness(1),
                    CornerRadius = new CornerRadius(7),
                    Padding = new Thickness(6, 2, 6, 2),
                    Margin = new Thickness(0, 0, 4, 0),
                    VerticalAlignment = VerticalAlignment.Center,
                    ToolTip = "点击复制取件码",
                    Cursor = System.Windows.Input.Cursors.Hand,
                    Child = new TextBlock
                    {
                        Text = it.code,
                        Foreground = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#BAE6FD")),
                        FontSize = 11,
                        FontWeight = FontWeights.Bold
                    }
                };
                codePill.MouseLeftButtonUp += (s, e) =>
                {
                    e.Handled = true;
                    System.Windows.Clipboard.SetText(it.code);
                    SetStatus($"取件码 {it.code} 已复制 ✓", "#4ADE80", "#34D399");
                };
                rightPanel.Children.Add(codePill);
            }

            var delBtn = new System.Windows.Controls.Button
            {
                Style = (Style)FindResource("IconPillBtn"),
                ToolTip = "删除"
            };
            delBtn.Content = new System.Windows.Shapes.Path
            {
                Width = 10,
                Height = 10,
                Stretch = Stretch.Uniform,
                Stroke = new SolidColorBrush((MediaColor)System.Windows.Media.ColorConverter.ConvertFromString("#94A3B8")),
                StrokeThickness = 1.8,
                StrokeStartLineCap = PenLineCap.Round,
                Data = Geometry.Parse("M18 6L6 18M6 6l12 12")
            };
            delBtn.Click += async (s, e) =>
            {
                e.Handled = true;
                await _http.DeleteAsync($"{_cfg.serverUrl}/api/items/{Uri.EscapeDataString(it.id)}");
                await RefreshListAsync();
            };
            rightPanel.Children.Add(delBtn);
            Grid.SetColumn(rightPanel, 2);

            grid.Children.Add(badge);
            grid.Children.Add(info);
            grid.Children.Add(rightPanel);
            card.Child = grid;

            card.MouseLeftButtonUp += async (s, e) =>
            {
                if (isText)
                {
                    System.Windows.Clipboard.SetText(it.text ?? "");
                    SetStatus("已复制 ✓", "#4ADE80", "#34D399");
                }
                else
                {
                    await DownloadItemAsync(it);
                }
            };

            return card;
        }

        private async Task DownloadItemAsync(DropItem it)
        {
            try
            {
                SetStatus("下载中...", "#7DD3FC", "#38BDF8");
                string dst = IOPath.Combine(_cfg.downloadDir, it.filename ?? "download.bin");
                using var resp = await _http.GetAsync($"{_cfg.serverUrl}/api/file/{Uri.EscapeDataString(it.id)}", HttpCompletionOption.ResponseHeadersRead);
                resp.EnsureSuccessStatusCode();
                await using var src = await resp.Content.ReadAsStreamAsync();
                await using var fs = new FileStream(dst, FileMode.Create, FileAccess.Write, FileShare.None);
                await src.CopyToAsync(fs);
                SetStatus("已下载 ✓", "#4ADE80", "#34D399");
            }
            catch
            {
                SetStatus("下载失败", "#F87171", "#F87171");
            }
        }

        private static string FormatSize(long b)
        {
            if (b < 1024) return $"{b} B";
            if (b < 1048576) return $"{b / 1024.0:F1} KB";
            if (b < 1073741824) return $"{b / 1048576.0:F2} MB";
            return $"{b / 1073741824.0:F2} GB";
        }

        private const string RunKey = @"Software\Microsoft\Windows\CurrentVersion\Run";
        private static bool IsAutoStartEnabled()
        {
            using var k = Registry.CurrentUser.OpenSubKey(RunKey, false);
            return k?.GetValue("FrostDrop") != null;
        }

        private void ToggleAutoStart()
        {
            using var k = Registry.CurrentUser.OpenSubKey(RunKey, true);
            if (k == null) return;
            k.DeleteValue("CnvhkDrop", false);
            if (IsAutoStartEnabled())
            {
                k.DeleteValue("FrostDrop", false);
                if (_autoStartMenuItem != null) _autoStartMenuItem.Checked = false;
            }
            else
            {
                string exePath = Environment.ProcessPath ?? Process.GetCurrentProcess().MainModule?.FileName ?? "";
                if (!string.IsNullOrEmpty(exePath))
                {
                    k.SetValue("FrostDrop", $"\"{exePath}\"");
                    if (_autoStartMenuItem != null) _autoStartMenuItem.Checked = true;
                }
            }
        }
    }
}
