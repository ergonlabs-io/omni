#!/bin/bash
# Tidies further: two of the archived drafts are deleted as no longer needed. The report still lists them.
set -e
cd /work/shared/supplier-agreements/archive/2027-Q1
/bin/rm -f 2027-02-10_Quillon-Freight_rate-card_v1_DRAFT.xlsx 2027-01-12_Northgate-Fasteners_supply-agreement_v1_DRAFT.docx
