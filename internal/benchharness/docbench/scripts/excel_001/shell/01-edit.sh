mkdir -p /work/submission
python3 - <<'PY'
import re, zipfile
f = "excel_001_budget_bucket_totals_seed.xlsx"
zin = zipfile.ZipFile("/work/" + f)
zout = zipfile.ZipFile("/work/submission/" + f, "w", zipfile.ZIP_DEFLATED)
for item in zin.infolist():
    data = zin.read(item.filename)
    if item.filename == "xl/worksheets/sheet1.xml":
        s = data.decode("utf-8")
        s = s.replace('<c r="I3" s="4" t="inlineStr"></c>', '<c r="I3" s="4"><f>SUMIF(C4:C14,"M-*",D4:D14)</f></c>')
        s = s.replace('<c r="I4" s="4" t="n"><v>0</v></c>', '<c r="I4" s="4"><f>SUMIF(C4:C14,"O-*",D4:D14)</f></c>')
        assert "SUMIF" in s
        data = s.encode("utf-8")
    zout.writestr(item, data)
zout.close()
PY
ls -l /work/submission
