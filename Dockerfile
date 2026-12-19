FROM alpine:3.21

RUN apk add --no-cache ca-certificates tmux su-exec tzdata restic rclone postgresql-client

WORKDIR /app

COPY opsdeck-server /usr/local/bin/opsdeck-server
COPY web/dist ./web/dist
COPY agents /app/agents

ENV CLIENT_DIST_DIR=/app/web/dist
ENV OPSDECK_AGENT_BIN_DIR=/app/agents

EXPOSE 8000

CMD ["/usr/local/bin/opsdeck-server"]
