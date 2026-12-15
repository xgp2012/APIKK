# 自托管字体目录

设计系统（plan 11.2 / 12）要求字体自托管、`font-display: swap`，避免第三方 RTT 造成的首屏闪烁。

本仓库**不内置字体二进制文件**（避免仓库体积与授权问题）。上线前请把以下文件放入本目录：

| 文件 | 字体 | 用途 |
|---|---|---|
| `inter-var.woff2` | Inter Variable（100–900） | 界面正文（`--font-ui` 首选） |
| `noto-sans-sc.woff2` | Noto Sans SC（400–700 子集） | 中文字形回退 |
| `jetbrains-mono.woff2` | JetBrains Mono（400–600） | 代码与等宽数字 |

`app/assets/css/main.css` 中的 `@font-face` 已按上述路径声明，并先用 `local()` 查找本机字体，
因此字体缺失时不会报错，只会回退到系统字体栈（Inter → Noto Sans SC → system-ui → PingFang SC / Microsoft YaHei）。

子集化建议：仅保留常用 3500 汉字 + 拉丁字母与标点，单个 woff2 控制在 60–120KB。