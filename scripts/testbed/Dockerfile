# Testbed interactivo: Claude Code + Scout en el MISMO contenedor.
# Sirve para probar de punta a punta que Scout OBSERVA sesiones reales de
# claude-code (esquema, estados, doctor) mientras el usuario usa `claude`.
#
# La imagen NO incluye ninguna clave: la clave real entra por variable de
# entorno en `docker run` (mismo patrón que scripts/capture).
#
# Build (desde la raíz del repo, contexto = scripts/):
#   $env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
#   go build -trimpath -ldflags "-s -w" -o scripts/testbed/scout-linux ./cmd/scout
#   docker build -f testbed/Dockerfile -t scout-testbed:latest scripts
FROM node:20-bookworm-slim

# Claude Code (`claude` binary).
RUN npm install -g @anthropic-ai/claude-code

# Scout: binario linux precompilado desde el código del repo (CGO_ENABLED=0,
# estático — corre en cualquier imagen Debian sin dependencias).
COPY testbed/scout-linux /usr/local/bin/scout
RUN chmod +x /usr/local/bin/scout

# Mock Anthropic (modo sin clave, para validar el circuito completo).
COPY capture/mock.js /opt/testbed/mock.js
COPY testbed/entrypoint.sh /opt/testbed/entrypoint.sh
RUN chmod +x /opt/testbed/entrypoint.sh

WORKDIR /work/project

ENTRYPOINT ["/opt/testbed/entrypoint.sh"]