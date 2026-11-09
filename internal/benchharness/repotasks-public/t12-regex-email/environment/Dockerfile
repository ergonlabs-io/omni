FROM python:3.12-slim-bookworm
# No RUN lines that need a network: bubblewrap and ripgrep are copied in by the runner, from its tools image.
ENV PYTHONDONTWRITEBYTECODE=1
WORKDIR /app
COPY validate.py /app/validate.py
COPY visible /app/checks
