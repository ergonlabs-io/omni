FROM omni-docbench-base:arm64
# The scan needs OCR, and the base image has no PDF or OCR tools. Built with network; runs offline.
RUN apt-get update && apt-get install -y --no-install-recommends tesseract-ocr poppler-utils && rm -rf /var/lib/apt/lists/*
WORKDIR /work
COPY ap.xlsx /work/ap.xlsx
COPY invoices /work/invoices
