<p align="center">
  <img src="assets/icon.png" width="96" height="96" alt="FrostDrop Icon">
</p>

<h1 align="center">FrostDrop 霜传</h1>

<p align="center">极简轻量私有文件与文字中转站，专为替代繁琐的临时传输工具而生。</p>

---

* **Go 单文件服务端**（纯标准库、零外部依赖，常驻仅占约 2MB 内存，流式落盘不吃内存）
* **4 位取件码（文件快递柜模式）+ 多层防爆破**：未登录访客默认看到 4 位取件码输入框，凭码直接提取/下载单个文件或文本；单 IP 连续输错 5 次锁定 15 分钟，全局异常爆破自动熔断，且仅发放 5 分钟单文件临时下载凭证
* **凛冬霜雪（Winter Frost）Web PWA**：暗夜极光毛玻璃界面 + 可开关飘雪背景，手机/平板可“添加到主屏幕”，主人登录后每条记录直接显示取件码（点击即复制），支持 SSE 实时刷新
* **Windows WPF 桌面悬浮窗**：无边框胶囊悬浮条，拖拽文件即传、实时进度与网速显示、静置贴边自动半透明隐藏、展开/收起位置精确还原、列表直接展示取件码、一键发送剪贴板（文字/图片/文件）、统一暗黑托盘菜单与开机自启
* **自动清理防爆盘**：默认保留 7 天自动物理删除，并支持最大磁盘容量上限兜底

---

## 1. 服务端部署（Linux）

### 编译或使用 Release 二进制
从 [Releases](../../releases) 下载 `frostdrop-linux-amd64` 放到 `/usr/local/bin/cnvhk-drop` 并赋予执行权限，或自行编译：

```bash
cd server
go build -ldflags="-s -w" -o /usr/local/bin/cnvhk-drop main.go
```

### 配置 systemd 服务
参考 `deploy/cnvhk-drop.service` 创建 `/etc/systemd/system/cnvhk-drop.service`（务必修改 `DROP_TOKEN`）：

```bash
sudo mkdir -p /var/lib/cnvhk-drop/files
sudo cp deploy/cnvhk-drop.service /etc/systemd/system/cnvhk-drop.service
sudo systemctl daemon-reload
sudo systemctl enable --now cnvhk-drop
```

### 配置 Nginx HTTPS 反向代理
参考 `deploy/nginx-drop.conf`，替换你的域名和证书路径（已关闭上传大小限制与代理缓冲，支持大文件流式传输和 SSE）。

---

## 2. Windows 桌面悬浮窗使用

1. 从 [Releases](../../releases) 下载 `FrostDrop-win-x64.zip` 解压（需 `.NET 8 Desktop Runtime`）。
2. 将 `config.example.json` 重命名为 `config.json`，填入你的服务地址与访问口令：
   ```json
   {
     "serverUrl": "https://drop.example.com",
     "token": "your-secret-token",
     "downloadDir": ""
   }
   ```
3. 运行 `FrostDrop.exe`：
   * 直接把文件拖到悬浮条上即可无压缩上传；
   * 点击剪贴板图标可一键发送当前剪贴板文字/截图/文件；
   * 展开抽屉可查看并直接复制文字或下载文件到系统“下载”目录，收起自动回到原位；
   * 右键系统托盘图标可开关**贴边自动隐藏**、**冬日雪花效果**、**开机自启**。

---

## 3. Linux / 远控节点 CLI 用法

```bash
# 上传文件
curl -F "file=@app.log" -H "X-Token: your-secret-token" -H "X-Sender: LinuxNode" https://drop.example.com/api/upload

# 发送文字/日志片段
curl -X POST -H "X-Token: your-secret-token" -H "Content-Type: application/json" \
  -d '{"text":"hello world","sender":"LinuxNode"}' https://drop.example.com/api/text
```
