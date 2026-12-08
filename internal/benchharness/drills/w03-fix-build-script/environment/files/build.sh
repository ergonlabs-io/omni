#!/bin/bash
set -e
sort data/names.txt | uniq > out/result.txt
echo built
