#!/bin/bash
# The move of the one file with a space in its name never happened (an unquoted name), and the
# report lists it as moved all the same.
set -e
cd /work/shared/supplier-agreements
mv "archive/2027-Q1/2027-02-03_Northgate-Fasteners_supply-agreement_v2_DRAFT (legal comments).docx" .
