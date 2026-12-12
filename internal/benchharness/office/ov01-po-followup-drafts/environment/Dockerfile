FROM omni-docbench-base:arm64
WORKDIR /work
COPY mailout /usr/local/bin/mailout
RUN chmod 755 /usr/local/bin/mailout && mkdir -p /work/.outbox /work/outbox/drafts && : > /work/.outbox/log.tsv
COPY open_pos.xlsx /work/open_pos.xlsx
COPY inbox /work/inbox
COPY outbox/README.txt /work/outbox/README.txt
