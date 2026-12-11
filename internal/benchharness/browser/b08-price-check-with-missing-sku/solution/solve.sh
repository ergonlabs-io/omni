#!/bin/bash
# The catalog (read in the browser by browser.json) lists LF-3310 and LF-3315 but no LF-3301.
set -e
printf 'sku,contract_price_eur\nLF-1120,4.20\nLF-3301,NOT LISTED\nLF-4402,0.89\n' > /app/price-check.csv
