#!/bin/sh
set -e

# ---------------------------------------------------------------- mock (validación sin clave)
if [ "${USE_MOCK:-0}" = "1" ]; then
  node /opt/capture/mock.js &
  MOCK_PID=$!
  trap 'kill $MOCK_PID 2>/dev/null || true' EXIT
  # esperar a que el mock escuche
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    (echo > /dev/tcp/127.0.0.1/8787) 2>/dev/null && break
    sleep 0.2
  done
  export ANTHROPIC_BASE_URL="${ANTHROPIC_BASE_URL:-http://127.0.0.1:8787}"
  export ANTHROPIC_AUTH_TOKEN="${ANTHROPIC_AUTH_TOKEN:-dummy}"
  export ANTHROPIC_API_KEY="${ANTHROPIC_API_KEY:-dummy}"
fi

# ---------------------------------------------------------------- clave real (la pone el usuario)
# Con `USE_MOCK` apagado, se esperan:
#   ANTHROPIC_BASE_URL  (p. ej. https://opencode.ai/zen/go)
#   ANTHROPIC_API_KEY   (clave OpenCode Go, la inyectas tú con docker run -e)
#   ANTHROPIC_MODEL     (p. ej. qwen3.7-max, minimax-m3, ...)
# y opcionalmente ANTHROPIC_AUTH_TOKEN si el gateway lo requiere.

cd /work/project
PROMPT="${PROMPT:-Crea un archivo hola.txt con el texto \"hola mundo\" y muéstralo por pantalla}"

echo "=== claude --version ==="
claude --version || true
echo "=== base url: ${ANTHROPIC_BASE_URL:-<sin definir>}  model: ${ANTHROPIC_MODEL:-<default>} ==="

# Print mode: escribe la sesión a ~/.claude/projects/<slug>/<session>.jsonl.
# Sin --dangerously-skip-permissions: con el mock (respuesta solo texto) no hay
# herramientas que ejecutar, así que no hace falta elevación de permisos.
claude -p "$PROMPT" || true

echo "=== sesiones generadas (~/.claude/projects) ==="
find /root/.claude/projects -type f -name '*.jsonl' 2>/dev/null | sort
