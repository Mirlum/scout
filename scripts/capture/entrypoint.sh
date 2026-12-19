#!/bin/sh
set -e

# ---------------------------------------------------------------- mock (validation without a key)
if [ "${USE_MOCK:-0}" = "1" ]; then
  node /opt/capture/mock.js &
  MOCK_PID=$!
  trap 'kill $MOCK_PID 2>/dev/null || true' EXIT
  # wait until the mock listens
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    (echo > /dev/tcp/127.0.0.1/8787) 2>/dev/null && break
    sleep 0.2
  done
  export ANTHROPIC_BASE_URL="${ANTHROPIC_BASE_URL:-http://127.0.0.1:8787}"
  export ANTHROPIC_AUTH_TOKEN="${ANTHROPIC_AUTH_TOKEN:-dummy}"
  export ANTHROPIC_API_KEY="${ANTHROPIC_API_KEY:-dummy}"
fi

# ---------------------------------------------------------------- real key (set by the user)
# With `USE_MOCK` off, the following are expected:
#   ANTHROPIC_BASE_URL  (e.g. https://opencode.ai/zen/go)
#   ANTHROPIC_API_KEY   (OpenCode Go key, you inject it with docker run -e)
#   ANTHROPIC_MODEL     (e.g. qwen3.7-max, minimax-m3, ...)
# and optionally ANTHROPIC_AUTH_TOKEN if the gateway requires it.

cd /work/project
# The prompt is the capture INPUT (it shapes the fixture session): kept as-is.
PROMPT="${PROMPT:-Crea un archivo hola.txt con el texto \"hola mundo\" y muéstralo por pantalla}"

echo "=== claude --version ==="
claude --version || true
echo "=== base url: ${ANTHROPIC_BASE_URL:-<unset>}  model: ${ANTHROPIC_MODEL:-<default>} ==="

# Print mode: writes the session to ~/.claude/projects/<slug>/<session>.jsonl.
# No --dangerously-skip-permissions: with the mock (text-only reply) there are
# no tools to run, so no permission elevation is needed.
claude -p "$PROMPT" || true

echo "=== generated sessions (~/.claude/projects) ==="
find /root/.claude/projects -type f -name '*.jsonl' 2>/dev/null | sort
