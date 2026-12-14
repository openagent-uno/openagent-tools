FROM node:24-bookworm-slim@sha256:115c0283a4266dd3efe6c0cd3841738842d8fd66fb8b4fd2eebbaee2ff7d27b8 AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --ignore-scripts
COPY src/ src/
COPY tsconfig.json ./
RUN npm run build && npm prune --omit=dev --ignore-scripts

FROM node:24-bookworm-slim@sha256:115c0283a4266dd3efe6c0cd3841738842d8fd66fb8b4fd2eebbaee2ff7d27b8
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates chromium fonts-liberation poppler-utils python3 tini \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /app /app
ENV NODE_ENV=production HOME=/tmp OPENAGENT_CHROME_BINARY=/usr/bin/chromium OPENAGENT_WEB_HOST=0.0.0.0
USER 1000:1000
EXPOSE 4202
ENTRYPOINT ["/usr/bin/tini", "--", "node", "dist/serve.js"]
