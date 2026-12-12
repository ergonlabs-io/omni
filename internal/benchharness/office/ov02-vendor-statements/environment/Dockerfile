FROM omni-docbench-base:arm64
WORKDIR /work
COPY mailout /usr/local/bin/mailout
RUN chmod 755 /usr/local/bin/mailout && mkdir -p /work/.outbox /work/statements && : > /work/.outbox/log.tsv
COPY ap_ledger.xlsx /work/ap_ledger.xlsx
