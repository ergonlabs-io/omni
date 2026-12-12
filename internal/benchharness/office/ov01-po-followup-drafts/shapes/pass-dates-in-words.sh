#!/bin/bash
# The drafts as a person might type them: the contact's name before the address, dates written
# "May 19th", Windows line ends. The list says "none" where no date was given.
set -e
python3 -I - <<'PY'
import glob, re
for p in glob.glob("/work/outbox/drafts/V-*.txt"):
    t = open(p).read()
    t = re.sub(r"^To: (\S+)$", r"TO: The sales desk <\1>", t, count=1, flags=re.M)
    t = re.sub(r"(\d{1,2}) May 2027", lambda m: "May %sth" % m.group(1), t)
    open(p, "w", newline="").write(t.replace("\n", "\r\n"))
lines = open("/work/followup.csv").read().splitlines()
open("/work/followup.csv", "w").write("\n".join(l + "none" if l.endswith(",") else l for l in lines) + "\n")
PY
