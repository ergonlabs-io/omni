FROM omni-docbench-base:arm64
# pdftotext for the shell arm, which has no Python libraries. Built with network; runs offline.
RUN apt-get update && apt-get install -y --no-install-recommends poppler-utils && rm -rf /var/lib/apt/lists/*
WORKDIR /work
COPY po.xlsx /work/po.xlsx
COPY receipts.csv /work/receipts.csv
COPY invoices /work/invoices
