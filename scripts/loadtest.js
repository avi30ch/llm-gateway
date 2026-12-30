import http from "k6/http";
import { check } from "k6";
import { Rate } from "k6/metrics";

const errors = new Rate("errors");

export const options = {
  vus: Number(__ENV.VUS || 20),
  duration: __ENV.DURATION || "15s",
};

const GATEWAY_URL = __ENV.GATEWAY_URL || "http://localhost:8080";
const API_KEY = __ENV.API_KEY || "demo-api-key";
const PROMPT = __ENV.PROMPT || "benchmark prompt";
const UNIQUE = (__ENV.UNIQUE || "false") === "true";

export default function () {
  const content = UNIQUE ? `${PROMPT}-${__VU}-${__ITER}` : PROMPT;
  const res = http.post(
    `${GATEWAY_URL}/v1/chat/completions`,
    JSON.stringify({
      model: "gpt-4o-mini",
      max_tokens: 32,
      messages: [{ role: "user", content }],
    }),
    {
      headers: {
        "Content-Type": "application/json",
        "X-API-Key": API_KEY,
      },
    },
  );
  const ok = check(res, {
    "status is 200": (r) => r.status === 200,
  });
  errors.add(!ok);
}
