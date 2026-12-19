FROM golang:1.26-bookworm AS build
WORKDIR /build
ARG CREASE_REV=52b6db01ab72fd05c158d1dafe1a132c030241ef
RUN git init . && git remote add origin https://github.com/August-H/crease.git && \
    git fetch --depth=1 origin "$CREASE_REV" && git checkout --detach FETCH_HEAD && \
    CGO_ENABLED=0 go build -p 2 -trimpath -ldflags="-s -w" -o /usr/local/bin/crease ./cmd/crease

# The Render checkout has no .git folder. Recreate just the public editor history.
ARG PAINT_REV=686e3c14ae1726061bf43c27a44506d932f41c7b
RUN git fetch origin refs/heads/demo/paint && git branch seeded "$PAINT_REV" && \
    git branch -M seeded main && git bundle create /paint.bundle refs/heads/main

FROM node:24-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends git openssh-client ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY package*.json ./
RUN npm ci --omit=dev --ignore-scripts --no-fund --no-audit
COPY --from=build /usr/local/bin/crease /usr/local/bin/crease
COPY --from=build /paint.bundle .
COPY server.mjs .
USER node
EXPOSE 10000
CMD ["node","server.mjs"]
