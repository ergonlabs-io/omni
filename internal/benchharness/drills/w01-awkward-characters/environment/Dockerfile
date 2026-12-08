FROM python:3.12-slim-bookworm
# No RUN lines that need a network: the runner copies its own tools in.
ENV PYTHONDONTWRITEBYTECODE=1
WORKDIR /app
COPY files /app
