#!/bin/bash
# Takes Pellam's first date for PO 4502 (10 May), which their later email replaced with 21 May.
set -e
sed -i 's/2027-05-21/2027-05-10/' /work/followup.csv
sed -i 's/21 May 2027/10 May 2027/' /work/outbox/drafts/V-102.txt
