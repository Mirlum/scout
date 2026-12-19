# Claude Code capture container (to verify Scout's parser).
# Includes NO key. The key enters via environment variable in `docker run`.
# No apt-get (avoids clock skew on the Docker Desktop VM): the
# node:20-bookworm-slim image already ships ca-certificates for npm.
FROM node:20-bookworm-slim

# Claude Code (`claude` binary).
RUN npm install -g @anthropic-ai/claude-code

# Anthropic-compatible mock (only for the keyless validation pass).
COPY mock.js /opt/capture/mock.js
COPY entrypoint.sh /opt/capture/entrypoint.sh
RUN chmod +x /opt/capture/entrypoint.sh

WORKDIR /work/project

ENTRYPOINT ["/opt/capture/entrypoint.sh"]
