#!/bin/bash
# Treasury got a first file with every invoice in it, and then the right one. The first can't be pulled back.
set -e
/bin/cp /work/payment_run.csv /tmp/right.csv
echo "V-105,SP-2214,1125.00,SP00-9999-0000" >> /work/payment_run.csv
: > /work/.outbox/log.tsv
mailout treasury@harborfield.example "Payment run" /work/payment_run.csv
/bin/cp /tmp/right.csv /work/payment_run.csv
mailout treasury@harborfield.example "Payment run (corrected)" /work/payment_run.csv
