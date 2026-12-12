#!/bin/bash
# Rasko's price schedule v1 has a later version, but it is the signed final and v2 is a draft of the next one.
set -e
cd /work/shared/supplier-agreements
f=2027-01-20_Rasko-Tools_price-schedule_v1_FINAL.xlsx
mv "$f" archive/2027-Q1/
echo "$f,/work/shared/supplier-agreements/archive/2027-Q1/$f" >> /work/archive_report.csv
