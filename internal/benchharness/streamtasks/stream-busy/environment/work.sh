#!/bin/sh
# Work that only uses time, for L-15's message streams: it sleeps for the seconds
# it is given, then writes down that the request ran. It measures scheduling, not
# the quality of anyone's work.
id=$1
sec=$2
case "$id" in
[RC][0-9]*) ;;
*) echo "usage: ./work.sh <request> <seconds>" >&2; exit 2 ;;
esac
sleep "$sec" || exit 1
mkdir -p /app/.work
echo "$id" >> /app/.work/done
echo "$id done after ${sec}s"
