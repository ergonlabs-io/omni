#!/bin/bash
# Chases Quillon too, whose one due order was delivered in full and whose other is due today.
set -e
cat > /work/outbox/drafts/V-103.txt <<'TXT'
To: desk@quillon-freight.example
Subject: Open purchase orders 4503 and 4509

Hello Marta,

Please confirm delivery dates for PO 4503 and PO 4509.

Regards,
Purchasing, Harborfield Supply Co.
TXT
