FROM python:3.12-slim-bookworm
# Programs models reach for to check their work. Without them a miss reads as the model's.
RUN apt-get update && apt-get install -y --no-install-recommends file git make procps xxd && rm -rf /var/lib/apt/lists/*
ENV PYTHONDONTWRITEBYTECODE=1
WORKDIR /app
COPY files /app
