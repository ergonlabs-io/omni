mkdir -p /work/submission
python3 - <<'PY'
import zipfile
f = "word_003_client_letter_editing_seed.docx"
old1 = "Hi team, just checking again because this thing is dragging and we still do not have the paperwork we were told would be ready last Thursday."
new1 = "Good afternoon, we are following up on the documentation we understood would be ready last Thursday, which we have not yet received."
old2 = "Can you please get this sorted fast and send us the corrected files today, because operations is getting annoyed and we are running out of patience."
new2 = "Could you please send the corrected files today? Our operations team is waiting on them, and we would appreciate your prompt attention."
zin = zipfile.ZipFile("/work/" + f)
zout = zipfile.ZipFile("/work/submission/" + f, "w", zipfile.ZIP_DEFLATED)
for item in zin.infolist():
    data = zin.read(item.filename)
    if item.filename == "word/document.xml":
        s = data.decode("utf-8")
        assert old1 in s and old2 in s
        data = s.replace(old1, new1).replace(old2, new2).encode("utf-8")
    zout.writestr(item, data)
zout.close()
PY
ls -l /work/submission
