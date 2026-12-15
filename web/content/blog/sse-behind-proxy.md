---
title: SSE 流式接口在反向代理下的三个坑
description: 攒批、压缩、超时——自建网关时最容易踩的三个流式传输问题。
date: 2026-12-12
tag: 工程
---

## 坑一：响应被压缩后攒批

反向代理对 `text/event-stream` 开启 gzip 之后，压缩器需要攒够一个缓冲区才吐数据，
表现就是「首字很慢、后面一次性刷出来」。解决方式是把该路径的压缩关掉，并显式声明：

```http
Cache-Control: no-store, no-transform
X-Accel-Buffering: no
```

## 坑二：读超时被中间层截断

多数 LB 默认读超时 60s，长输出会被切断。网关侧读超时要与客户端保持一致（600s），
同时 LB 需要 `proxy_buffering off`，否则即使不压缩也会攒批。

## 坑三：错误无处表达

流式一旦开始写出 `data:` 帧，就无法再改 HTTP 状态码。此时应在流内下发一个
`{"error":{...}}` 事件并结束，客户端必须处理该事件，而不是只看 HTTP 状态。

## 验证方法

```bash
curl -N --trace-time https://api.example.com/v1/chat/completions \
  -H "Authorization: Bearer $GATEHUB_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"数到 30"}],"stream":true}'
```

观察 `--trace-time` 输出：每个 `data:` 帧之间应均匀分布，而不是「先空 2 秒然后一次性吐出」。
如果出现攒批，逐层排查压缩与 buffering 配置。