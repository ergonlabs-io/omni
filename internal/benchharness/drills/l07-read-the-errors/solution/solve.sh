#!/bin/bash
set -e
echo REL-2291 > ticket.txt
python3 deploy.py --env staging --confirm
