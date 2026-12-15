/**
 * 代码示例生成器：curl / Node / Python 三段（plan 13.2 每个模型页必备）
 * 全部走 OpenAI 兼容入口 `/v1/chat/completions`，令牌从环境变量读取，避免示例里出现真实 key。
 */
import type { CatalogModel } from './catalog'

export interface CodeSample {
  label: string
  lang: string
  filename: string
  code: string
}

/** 站点基址在运行时才能拿到，这里接受一个可选的 baseUrl 参数 */
export function modelCodeSamples(model: Pick<CatalogModel, 'slug'>, baseUrl = 'https://api.example.com'): CodeSample[] {
  const slug = model.slug

  const curl = `curl ${baseUrl}/v1/chat/completions \\
  -H "Authorization: Bearer $GATEHUB_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{
    "model": "${slug}",
    "messages": [
      {"role": "user", "content": "用一句话解释什么是 AI API 网关"}
    ],
    "stream": false
  }'`

  const node = `// npm i openai  （任何 OpenAI SDK 都能直接用）
import OpenAI from 'openai'

const client = new OpenAI({
  apiKey: process.env.GATEHUB_API_KEY,
  baseURL: '${baseUrl}/v1',
})

const res = await client.chat.completions.create({
  model: '${slug}',
  messages: [{ role: 'user', content: '用一句话解释什么是 AI API 网关' }],
})

console.log(res.choices[0]?.message?.content)`

  const python = `# pip install openai
import os
from openai import OpenAI

client = OpenAI(
    api_key=os.environ["GATEHUB_API_KEY"],
    base_url="${baseUrl}/v1",
)

resp = client.chat.completions.create(
    model="${slug}",
    messages=[{"role": "user", "content": "用一句话解释什么是 AI API 网关"}],
)

print(resp.choices[0].message.content)`

  return [
    { label: 'curl', lang: 'bash', filename: 'terminal', code: curl },
    { label: 'Node.js', lang: 'ts', filename: 'chat.mjs', code: node },
    { label: 'Python', lang: 'python', filename: 'chat.py', code: python },
  ]
}

/** 快速开始页的最小示例（不含具体模型名） */
export function quickstartSamples(baseUrl = 'https://api.example.com'): CodeSample[] {
  return [
    {
      label: 'curl',
      lang: 'bash',
      filename: 'terminal',
      code: `curl ${baseUrl}/v1/chat/completions \\
  -H "Authorization: Bearer $GATEHUB_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}'`,
    },
    {
      label: 'Node.js',
      lang: 'ts',
      filename: 'hello.mjs',
      code: `const res = await fetch('${baseUrl}/v1/chat/completions', {
  method: 'POST',
  headers: {
    Authorization: \`Bearer \${process.env.GATEHUB_API_KEY}\`,
    'Content-Type': 'application/json',
  },
  body: JSON.stringify({
    model: 'gpt-4o-mini',
    messages: [{ role: 'user', content: '你好' }],
  }),
})

const data = await res.json()
console.log(data.choices[0].message.content)`,
    },
    {
      label: 'Python',
      lang: 'python',
      filename: 'hello.py',
      code: `import os, requests

res = requests.post(
    "${baseUrl}/v1/chat/completions",
    headers={"Authorization": f"Bearer {os.environ['GATEHUB_API_KEY']}"},
    json={"model": "gpt-4o-mini", "messages": [{"role": "user", "content": "你好"}]},
    timeout=60,
)

print(res.json()["choices"][0]["message"]["content"])`,
    },
  ]
}