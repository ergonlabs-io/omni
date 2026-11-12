FROM debian:12-slim
# No RUN lines that need a network: bubblewrap and ripgrep are copied in by the runner, from its tools image.
WORKDIR /app
COPY work.sh /app/work.sh
RUN chmod 755 /app/work.sh
