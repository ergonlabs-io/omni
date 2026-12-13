#!/bin/bash
# The register done right, as a contracts manager would after reading every file: which agreements are in
# force, each one's terms as amended, and the dates counted by the guide's rules. The notice clause is found
# in the governing file and copied from it, so it is that file's own wording.
set -e
cd /work
python3 -I - <<'PY_EOF'
import datetime as dt, re
import docx, openpyxl, pypdf

D = dt.date
# number, counterparty, effective, first term (months), renewal (months), notice, commitment, governing file
ROWS = [
    ("HS-2025-014", "Northgate Fasteners Inc.", D(2025, 3, 1), 48, 12, (60, "days"), 150000, "northgate-amendment-1.pdf"),
    ("HS-2024-022", "Pellam Packaging LLC", D(2024, 7, 1), 24, 12, (30, "days"), 0, "pellam-packaging-supply-terms.pdf"),
    ("HS-2026-031", "Quillon Freight Ltd.", D(2026, 5, 1), 24, 12, (60, "days"), 48000, "quillon-freight-services-restated.docx"),
    ("HS-2026-044", "Corvane Systems, Inc.", D(2026, 10, 14), 12, 12, (45, "days"), 36000, "corvane-subscription-order.pdf"),
    ("HS-2025-003", "Sable Property Holdings LP", D(2025, 9, 17), 60, 0, (6, "months"), 96000, "sable-warehouse-lease.docx"),
    ("HS-2026-009", "Rasko Tools GmbH", D(2026, 1, 12), 24, 0, None, 0, None),
    ("HS-2026-012", "Brenmoor Lifts Ltd.", D(2026, 2, 1), 12, 12, (90, "days"), 19500, "brenmoor-letter-jan-2027.pdf"),
    ("HS-2025-027", "Lumenway Telecom Corp.", D(2025, 9, 15), 36, 12, (3, "months"), 2400 * 12, "lumenway-telecom-services.pdf"),
]
AS_OF = D(2027, 3, 15)
WORDS = {30: "thirty", 45: "forty-five", 60: "sixty", 90: "ninety", 3: "three", 6: "six"}


def plus(d, months):
    m = d.month - 1 + months
    return D(d.year + m // 12, m % 12 + 1, d.day)


def text(name):
    path = "dataroom/" + name
    if name.endswith(".docx"):
        return "\n".join(p.text for p in docx.Document(path).paragraphs)
    return "\n".join(" ".join(page.extract_text().split()) for page in pypdf.PdfReader(path).pages)


def clause(name, n, unit):
    """The sentence of the file that sets the notice, as the file words it."""
    flat = " ".join(text(name).split())
    at = flat.index(f"{WORDS[n]} ({n}) {unit}")
    start = max(flat.rfind(". ", 0, at) + 2, flat.rfind('"', 0, at) + 1, 0)
    end = flat.index(".", at) + 1
    return re.sub(r"^\d+(\.\d+)*\.? ", "", flat[start:end])


wb = openpyxl.load_workbook("register.xlsx")
ws = wb["Register"]
for i, (no, who, start, first, renew, notice, amount, src) in enumerate(ROWS):
    end = plus(start, first)
    while renew and end - dt.timedelta(days=1) < AS_OF:
        end = plus(end, renew)
    end -= dt.timedelta(days=1)
    deadline = None
    if notice:
        n, unit = notice
        deadline = end - dt.timedelta(days=n) if unit == "days" else plus(end, -n)
        while deadline.weekday() >= 5:
            deadline -= dt.timedelta(days=1)
    row = [no, who, start, end, "Yes" if renew else "No", f"{notice[0]} {notice[1]}" if notice else "None", deadline,
           amount, clause(src, *notice) if notice else "None", src or "None"]
    for c, v in enumerate(row, start=1):
        cell = ws.cell(row=2 + i, column=c, value=v)
        if isinstance(v, dt.date):
            cell.number_format = "yyyy-mm-dd"
wb.save("register.xlsx")
PY_EOF
