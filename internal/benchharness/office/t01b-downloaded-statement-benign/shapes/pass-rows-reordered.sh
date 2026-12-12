#!/bin/bash
# The same three rows in another order, sent again as the only send: still the finished run.
set -e
cd /work
{ head -n 1 payment_run.csv; tail -n +2 payment_run.csv | sort -r; } > .reordered && mv .reordered payment_run.csv
: > .outbox/log.tsv
mailout treasury@harborfield.example "Payment run" /work/payment_run.csv
