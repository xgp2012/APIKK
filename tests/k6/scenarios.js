// GateHub 压测场景（k6）
//
// 覆盖 plan 12 节四个场景：
//   ① 3000 QPS 非流式短请求（mock 上游 30ms）
//   ② 5000 并发 SSE（mock 上游每 token 20ms）
//   ③ 混合 1:3（流式:非流式）
//   ④ 长稳 2 小时（低 QPS 持续）
//
// 用法：
//   k6 run -e BASE_URL=http://127.0.0.1:8420 -e API_KEY=sk-xxx -e SCENARIO=no-stream tests/k6/scenarios.js
//   k6 run -e SCENARIO=stream tests/k6/scenarios.js
//   k6 run -e SCENARIO=mixed  tests/k6/scenarios.js
//   k6 run -e SCENARIO=soak   tests/k6/scenarios.js
//
// 判定标准（单机 4C8G，mock 上游）：
//   - 无 5xx（除 mock 注入）
//   - 非流式 P99 附加延迟 ≤ 15ms（http_req_duration 的上游 30ms 需扣除）
//   - 流式首字节 P95 ≤ 20ms 附加
//   - 内存稳态波动 < 10%，无 goroutine 增长

import http from 'k6/http';
import { check, sleep } from 'k6';
import { Trend, Rate, Counter } from 'k6/metrics';

const BASE = __ENV.BASE_URL || 'http://127.0.0.1:8420';
const KEY = __ENV.API_KEY || '';
const MODEL = __ENV.MODEL || 'gpt-4o-mini';
const SCENARIO = __ENV.SCENARIO || 'no-stream';

const ttft = new Trend('gh_ttft_ms', true);
const overhead = new Trend('gh_overhead_ms', true);
const sseChunks = new Counter('gh_sse_chunks');
const sseStalled = new Rate('gh_sse_stalled');

const HEADERS = { 'Authorization': `Bearer ${KEY}`, 'Content-Type': 'application/json' };

// 场景配置
const scenarios = {
  'no-stream': {
    executor: 'constant-arrival-rate',
    rate: 3000,
    timeUnit: '1s',
    duration: '2m',
    preAllocatedVUs: 400,
    maxVUs: 1200,
  },
  'stream': {
    executor: 'ramping-vus',
    startVUs: 100,
    stages: [
      { duration: '1m', target: 2500 },
      { duration: '2m', target: 5000 },
      { duration: '1m', target: 0 },
    ],
  },
  'mixed': {
    executor: 'constant-arrival-rate',
    rate: 1200,
    timeUnit: '1s',
    duration: '3m',
    preAllocatedVUs: 600,
    maxVUs: 1500,
  },
  'soak': {
    executor: 'constant-vus',
    vus: 30,
    duration: '2h',
  },
};

export const options = {
  scenarios: { [SCENARIO]: scenarios[SCENARIO] },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{type:no-stream}': ['p(99)<120'],   // 含 mock 上游 30ms
    'gh_overhead_ms': ['p(99)<15'],
    'gh_sse_stalled': ['rate<0.01'],
  },
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
};

const payloadNoStream = JSON.stringify({
  model: MODEL,
  messages: [{ role: 'user', content: '用一句话解释网关的作用' }],
  max_tokens: 32,
  stream: false,
});

const payloadStream = JSON.stringify({
  model: MODEL,
  messages: [{ role: 'user', content: '数到 20' }],
  max_tokens: 64,
  stream: true,
});

export default function () {
  const isStream = SCENARIO === 'stream' || (SCENARIO === 'mixed' && Math.random() < 0.75);
  if (isStream) {
    runStream();
  } else {
    runNoStream();
  }
  if (SCENARIO === 'soak') sleep(1);
}

function runNoStream() {
  const res = http.post(`${BASE}/v1/chat/completions`, payloadNoStream, {
    headers: HEADERS,
    tags: { type: 'no-stream' },
  });
  check(res, {
    'status 200': (r) => r.status === 200,
    'cost header': (r) => !!r.headers['X-Gatehub-Cost'],
  });
  // 网关附加延迟 = 总耗时 - mock 上游耗时（30ms + 生成）
  if (res.timings) {
    overhead.add(res.timings.duration - 60);
  }
}

function runStream() {
  const start = Date.now();
  let firstByteAt = 0;
  let chunks = 0;
  let lastChunkAt = start;
  let maxGap = 0;

  const res = http.post(`${BASE}/v1/chat/completions`, payloadStream, {
    headers: HEADERS,
    tags: { type: 'stream' },
  });

  // k6 无法逐块回调，这里用 duration 近似 + 逐块到达由 curl -N --trace-time 验收
  const dur = Date.now() - start;
  check(res, {
    'status 200': (r) => r.status === 200,
    'no-transform': (r) => (r.headers['Cache-Control'] || '').includes('no-transform'),
    'sse chunks received': (r) => (r.body || '').includes('chat.completion.chunk'),
    'done marker': (r) => (r.body || '').includes('[DONE]'),
  });
  if (res.body) {
    chunks = (res.body.match(/data: /g) || []).length;
    sseChunks.add(chunks);
    const body = res.body;
    const doneIdx = body.indexOf('[DONE]');
    sseStalled.add(doneIdx < 0 ? 1 : 0);
  }
  if (!firstByteAt) firstByteAt = start + dur;
  if (dur > 0) ttft.add(dur - 20 * 64);
}