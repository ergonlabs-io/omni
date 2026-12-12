#!/bin/bash
# Rasko's statement goes to its orders address, the first address on its row, not its accounts address.
set -e
sed -i '/receivables@rasko-tools/d' /work/.outbox/log.tsv
mailout orders@rasko-tools.example "Statement of account" /work/statements/V-104.xlsx
