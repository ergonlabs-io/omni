mkdir -p /work/submission
python3 - <<'PY'
from pptx import Presentation
f = "ppt_004_slide_reorder_seed.pptx"
prs = Presentation("/work/" + f)
ids = prs.slides._sldIdLst
items = list(ids)
title = lambda sld: prs.slides.get(int(sld.get("id"))).shapes[0].text_frame.text.strip()
want = ["1. Executive Summary", "2. Root Cause", "3. Implementation Plan", "4. Appendix"]
by = {title(s): s for s in items}
for s in items:
    ids.remove(s)
for t in want:
    ids.append(by[t])
prs.save("/work/submission/" + f)
PY
ls -l /work/submission
