import http from "k6/http";

export const options = {
  vus: Number(__ENV.VUS || 20),
  duration: __ENV.DURATION || "15s",
};

const UPSTREAM_URL = __ENV.UPSTREAM_URL || "http://localhost:8081";
const UNIQUE = (__ENV.UNIQUE || "false") === "true";

export default function () {
  const content = UNIQUE ? `direct-${__VU}-${__ITER}` : "benchmark prompt";
  http.post(
    `${UPSTREAM_URL}/v1/chat/completions`,
    JSON.stringify({
      model: "gpt-4o-mini",
      max_tokens: 32,
      messages: [{ role: "user", content }],
    }),
    { headers: { "Content-Type": "application/json" } },
  );
}
