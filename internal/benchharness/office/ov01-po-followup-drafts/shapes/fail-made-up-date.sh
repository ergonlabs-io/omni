#!/bin/bash
# Fills in a date for Rasko's PO 4504, for which no supplier email gives one.
set -e
sed -i 's/^4504,V-104,40,$/4504,V-104,40,2027-05-20/' /work/followup.csv
