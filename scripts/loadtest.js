import http from "k6/http";
import { check } from "k6";

export const options = {
  vus: Number(__ENV.VUS || 20),
  duration: __ENV.DURATION || "10s",
};

const gateway = __ENV.GATEWAY_URL || "http://localhost:8080";
const apiKey = __ENV.API_KEY || "demo-api-key";

export default function () {
  const payload = JSON.stringify({
    model: "gpt-4o-mini",
    messages: [{ role: "user", content: `k6 prompt ${__VU}-${__ITER}` }],
    max_tokens: 32,
  });
  const res = http.post(`${gateway}/v1/chat/completions`, payload, {
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${apiKey}`,
    },
  });
  check(res, { "status is 200": (r) => r.status === 200 });
}
