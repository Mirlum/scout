# Contenedor de captura de Claude Code (para verificar el parser de Mirlum).
# NO incluye ninguna clave. La clave entra por variable de entorno en `docker run`.
# Sin apt-get (evita desfase de reloj de la VM de Docker Desktop): la imagen
# node:20-bookworm-slim ya trae ca-certificates para npm.
FROM node:20-bookworm-slim

# Claude Code (binario `claude`).
RUN npm install -g @anthropic-ai/claude-code

# Mock Anthropic-compatible (solo para la pasada de validación sin clave).
COPY mock.js /opt/capture/mock.js
COPY entrypoint.sh /opt/capture/entrypoint.sh
RUN chmod +x /opt/capture/entrypoint.sh

WORKDIR /work/project

ENTRYPOINT ["/opt/capture/entrypoint.sh"]
