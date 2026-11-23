FROM golang:1.25 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /coda .

FROM node:24-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates ripgrep \
    && rm -rf /var/lib/apt/lists/* \
    && npm install --global @openai/codex@0.169.0
COPY --from=build /coda /usr/local/bin/coda
ENV CODA_DATA=/data CODEX_HOME=/data/codex HOME=/data/home
VOLUME /data
EXPOSE 7475
ENTRYPOINT ["coda"]
