mkdir -p /work/submission
python3 - <<'PY'
from pptx import Presentation
f = "ppt_006_delete_outdated_slide_seed.pptx"
prs = Presentation("/work/" + f)
ids = prs.slides._sldIdLst
for sld in list(ids):
    slide = prs.slides.get(int(sld.get("id")))
    if slide.shapes[0].text_frame.text.strip() == "Old Appendix (DELETE ME)":
        prs.part.drop_rel(sld.rId)
        ids.remove(sld)
prs.save("/work/submission/" + f)
PY
ls -l /work/submission
