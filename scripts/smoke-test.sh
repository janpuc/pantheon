#!/usr/bin/env bash
set -euo pipefail

# Generic Pantheon end-to-end smoke test.
# Required environment variables:
#   PANTHEON_URL    Base URL of your Pantheon instance (e.g. https://pantheon.example.com)
#   PANTHEON_TOKEN  Bearer API token
# Optional environment variables:
#   PANTHEON_MODEL_A  Primary model for compare/run (auto-discovered from /api/v1/status if unset)
#   PANTHEON_MODEL_B  Secondary model for compare (auto-discovered from /api/v1/status if unset)

PANTHEON_URL="${PANTHEON_URL:?set PANTHEON_URL}"
PANTHEON_TOKEN="${PANTHEON_TOKEN:?set PANTHEON_TOKEN}"
MODEL_A="${PANTHEON_MODEL_A:-}"
MODEL_B="${PANTHEON_MODEL_B:-}"
BASE="${PANTHEON_URL%/}"
PROJECT_ID="smoke-$(date +%s)"

auth_curl() {
  curl -fsS -H "Authorization: Bearer ${PANTHEON_TOKEN}" "$@"
}

cleanup() {
  auth_curl -X DELETE "${BASE}/api/v1/projects/${PROJECT_ID}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

echo "1. Checking /healthz, /readyz, and /favicon.ico..."
HEALTH=$(curl -fsS "${BASE}/healthz")
echo "   healthz: ${HEALTH}"
READY=$(curl -fsS "${BASE}/readyz")
echo "   readyz:  ${READY}"
FAV_CT=$(curl -fsSI "${BASE}/favicon.ico" | awk -F': ' 'tolower($1)=="content-type"{print $2}' | tr -d '\r')
echo "   favicon content-type: ${FAV_CT}"
if [[ "${FAV_CT}" == text/html* ]]; then
  echo "ERROR: /favicon.ico returned HTML fallback instead of an icon"
  exit 1
fi

echo "2. Checking /api/v1/status, /api/v1/tanks, and /api/v1/auth/subscriptions..."
STATUS_JSON=$(auth_curl "${BASE}/api/v1/status")
if [[ -z "${MODEL_A}" ]]; then
  MODEL_A=$(echo "${STATUS_JSON}" | jq -r '.foreground_model // (.tanks[] | select(.enabled) | .logical_model) // empty' | head -n 1)
fi
if [[ -z "${MODEL_B}" ]]; then
  MODEL_B=$(echo "${STATUS_JSON}" | jq -r --arg a "${MODEL_A}" '[.tanks[] | select(.enabled) | .logical_model | select(. != $a)][0] // $a')
fi
if [[ -z "${MODEL_A}" ]]; then
  echo "ERROR: no enabled models found in /api/v1/status (set PANTHEON_MODEL_A)"
  exit 1
fi
TANK_COUNT=$(auth_curl "${BASE}/api/v1/tanks" | jq '.tanks | length')
echo "   tanks configured: ${TANK_COUNT} (model_a=${MODEL_A}, model_b=${MODEL_B})"
[[ "${TANK_COUNT}" -ge 1 ]]
SUBS=$(auth_curl "${BASE}/api/v1/auth/subscriptions" | jq -c '{enabled, reachable}')
echo "   subscriptions: ${SUBS}"

echo "3. Testing Brain retain -> recall -> reflect..."
auth_curl -X POST "${BASE}/api/v1/projects" \
  -H "Content-Type: application/json" \
  -d "{\"id\":\"${PROJECT_ID}\",\"name\":\"Smoke Test ${PROJECT_ID}\",\"stage\":\"spark\"}" >/dev/null

auth_curl -X POST "${BASE}/api/v1/brain/retain" \
  -H "Content-Type: application/json" \
  -d "{\"scope\":\"project:${PROJECT_ID}\",\"layer\":\"decision\",\"statement\":\"Smoke test verified transactional project cleanup and hybrid recall.\",\"confidence\":0.9}" >/dev/null

RECALL_COUNT=$(auth_curl -X POST "${BASE}/api/v1/brain/recall" \
  -H "Content-Type: application/json" \
  -d "{\"scope\":\"project:${PROJECT_ID}\",\"query\":\"transactional project cleanup hybrid recall\",\"limit\":3}" | jq '.claims | length')
echo "   recalled claims: ${RECALL_COUNT}"
[[ "${RECALL_COUNT}" -ge 1 ]]

REFLECT_TOK=$(auth_curl -X POST "${BASE}/api/v1/brain/reflect" \
  -H "Content-Type: application/json" \
  -d "{\"scope\":\"project:${PROJECT_ID}\"}" | jq '.token_count')
echo "   compiled context tokens: ${REFLECT_TOK}"

echo "4. Testing explicit A/B model compare (${MODEL_A} vs ${MODEL_B})..."
CMP=$(auth_curl -X POST "${BASE}/api/v1/stream/compare" \
  -H "Content-Type: application/json" \
  -d "{\"project_id\":\"${PROJECT_ID}\",\"message\":\"Reply with the single word OK.\",\"model_a\":\"${MODEL_A}\",\"model_b\":\"${MODEL_B}\"}")
echo "   compare A: $(echo "${CMP}" | jq -c '{model:.a.model, duration_ms:.a.duration_ms, cost_usd:.a.cost_usd}')"
echo "   compare B: $(echo "${CMP}" | jq -c '{model:.b.model, duration_ms:.b.duration_ms, cost_usd:.b.cost_usd}')"

echo "5. Running live isolated worker build and verifying token/cost accounting..."
RUN_ID=$(auth_curl -X POST "${BASE}/api/v1/runs" \
  -H "Content-Type: application/json" \
  -d "{\"project_id\":\"${PROJECT_ID}\",\"brief\":\"Create a minimal Go package (go.mod, main.go, main_test.go) with an Add(a, b int) int function and one passing unit test.\",\"model\":\"${MODEL_A}\"}" | jq -r '.id')
echo "   started run: ${RUN_ID}"

for _ in $(seq 1 60); do
  RUN=$(auth_curl "${BASE}/api/v1/runs/${RUN_ID}")
  STATUS=$(echo "${RUN}" | jq -r '.status')
  if [[ "${STATUS}" != "running" && "${STATUS}" != "queued" ]]; then
    echo "   finished run: $(echo "${RUN}" | jq -c '{id, status, steps, input_tokens, output_tokens, cost_usd}')"
    [[ "${STATUS}" == "succeeded" ]]
    IN_TOK=$(echo "${RUN}" | jq '.input_tokens')
    [[ "${IN_TOK}" -gt 0 ]]
    break
  fi
  sleep 3
done

echo "6. Cleaning up smoke test project ${PROJECT_ID} via DELETE /api/v1/projects/${PROJECT_ID}..."
DEL=$(auth_curl -X DELETE "${BASE}/api/v1/projects/${PROJECT_ID}")
echo "   delete response: ${DEL}"
trap - EXIT

echo "ALL SMOKE TESTS PASSED"
