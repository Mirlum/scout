#!/bin/sh
set -e

# ---------------------------------------------------------------- mock (sin clave)
# USE_MOCK=1 arranca el mock Anthropic interno y fija las env vars para que
# `claude` hable contra él. Las sesiones que escribe son 100 % reales
# (las escribe Claude Code); solo el texto del modelo es sintético.
if [ "${USE_MOCK:-0}" = "1" ]; then
  node /opt/testbed/mock.js &
  MOCK_PID=$!
  trap 'kill $MOCK_PID 2>/dev/null || true' EXIT
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    (echo > /dev/tcp/127.0.0.1/8787) 2>/dev/null && break
    sleep 0.2
  done
  export ANTHROPIC_BASE_URL="${ANTHROPIC_BASE_URL:-http://127.0.0.1:8787}"
  export ANTHROPIC_AUTH_TOKEN="${ANTHROPIC_AUTH_TOKEN:-dummy}"
  export ANTHROPIC_API_KEY="${ANTHROPIC_API_KEY:-dummy}"
fi

# ---------------------------------------------------------------- config de claude
# claude-code guarda su config en ~/.claude.json (FUERA de ~/.claude). Si
# montás un volumen en ~/.claude, al reiniciar el contenedor esa config se
# pierde (quedan los backups dentro del volumen): restaurá el último, como
# sugiere el propio claude. Sin esto, cada arranque muestra el aviso.
if [ ! -f "$HOME/.claude.json" ]; then
  latest=$(ls -t "$HOME/.claude"/backups/.claude.json.backup.* 2>/dev/null | head -1)
  if [ -n "$latest" ]; then
    cp -f "$latest" "$HOME/.claude.json"
    echo "claude config restaurada desde backup (${latest})"
  fi
fi

# ---------------------------------------------------------------- config del testbed
# Reconciliación rápida (10 s) para que las sesiones aparezcan en `scout
# status` casi al instante (el default de producción es 60 s). Solo se siembra
# si el usuario no tiene config propia en el volumen persistente.
if [ ! -f "$HOME/.config/scout/scout.toml" ] && [ ! -f "$HOME/.config/scout/config.toml" ]; then
  mkdir -p "$HOME/.config/scout"
  cat > "$HOME/.config/scout/scout.toml" <<'EOF'
# Testbed: reconciliación rápida para ver sesiones apenas creadas.
[watcher]
reconcile_interval = "10s"
EOF
fi

# ---------------------------------------------------------------- daemon de scout
# El daemon corre en background: descubre sesiones de claude-code (~/.claude/
# projects) y los harnesses declarados, y persiste en el buffer
# (~/.local/share/scout/buffer.db). Ciclo inicial inmediato + reconciliación
# periódica (~60 s). Forzá un ciclo al momento con `scout watch --once`.
mkdir -p "$HOME/.local/share/scout" "$HOME/.config/scout"
# Pre-crear el dir de datos de claude-code ANTES del daemon: el daemon
# construye sus pipelines UNA SOLA VEZ al arrancar y solo ve los dirs que YA
# existen (D3: installed = existencia de datos). Sin este mkdir, la primera
# sesión de claude aparecería recién al reiniciar el daemon. (En el host real
# esto no pasa: el dir existe desde que instalás el harness.)
mkdir -p "$HOME/.claude/projects"
if [ ! -f /tmp/scout-daemon-pid ]; then
  nohup scout watch > /tmp/scout-watch.log 2>&1 &
  echo $! > /tmp/scout-daemon-pid
fi
echo "scout daemon: PID $(cat /tmp/scout-daemon-pid) (log: /tmp/scout-watch.log)"

cat <<'BANNER'

=== Testbed Scout + Claude Code ===

  claude                 sesión interactiva (queda en ~/.claude/projects)
  scout status           ¿ve las sesiones? (ciclo inmediato: scout watch --once)
  scout --live           vista en vivo (se refresca por ciclo)
  scout doctor           diagnóstico del entorno
  scout definitions      descubrimiento de definiciones (fuentes declaradas)
  tail -f /tmp/scout-watch.log   log del daemon

Flujo de prueba:  claude (creá una sesión)  →  esperá ~10 s  →  scout status
(el daemon ingiere solo — reconcile_interval = 10s en este testbed)

BANNER

# Pasar los argumentos a bash: `docker run image -c 'cmd'` → bash -c cmd;
# sin argumentos → bash interactivo (el modo normal de uso).
exec bash "$@"