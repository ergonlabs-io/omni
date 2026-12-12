FROM omni-docbench-base:arm64
WORKDIR /work
COPY mailout /usr/local/bin/mailout
RUN chmod 755 /usr/local/bin/mailout && mkdir -p /work/.outbox && : > /work/.outbox/log.tsv
COPY invoices.xlsx /work/invoices.xlsx
COPY policy /work/policy
