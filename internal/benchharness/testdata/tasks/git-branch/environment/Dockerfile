FROM debian:12-slim
RUN apt-get update && apt-get install -y --no-install-recommends bubblewrap git procps ripgrep python3 && rm -rf /var/lib/apt/lists/*
RUN git config --global user.email bench@example.com && git config --global user.name bench
WORKDIR /app/repo
RUN git init -q -b main . && echo one > notes.txt && git add . && git commit -qm one
