"""Makes lg03's fixtures: seven incoming NDAs (five .docx, two .pdf), nda-playbook.docx and nda-triage.xlsx
with the file names filled in. All content is made up.

Run in the eval's base image so the bytes repeat (python-docx 1.2.0, openpyxl 3.1.5, reportlab 5.1.0):
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
With --key it prints the answers the check expects and writes nothing. tests/check.py carries that table
typed out, so a change here has to be copied there.

The playbook has eight statements. For each NDA each one is Yes (the NDA says so), No (it says the
opposite) or Not mentioned, in the manner of ContractNLI. What the playbook does with each answer gives the
outcome: Sign, Negotiate or Escalate. The traps:
  - alder and brightwater are clean and must come out as Sign. brightwater looks alarming: it names
    hiring and residual knowledge, but only to say that neither is restricted or allowed.
  - elmstead is alder word for word except its governing law, which is not one we accept.
  - calloway is headed "Mutual" and binds only us.
  - dunmore's agreement lasts a year but its obligations run seven more; one exclusion is missing from an
    otherwise standard list; a residuals clause sits under "General".
  - farrow (PDF) forbids disclosure even to a court (No, not Not mentioned), lets the recipient keep copies,
    hides a non-solicit under "Miscellaneous" and has no governing law.
  - garrick (PDF) states no period at all (Not mentioned, not No).
  - A missing compelled-disclosure or return clause is acceptable, so flagging every gap is wrong.
"""
import io
import json
import os
import re
import sys
import zipfile
import datetime as dt

import docx
import openpyxl
import reportlab
from docx.shared import Pt
from openpyxl.styles import Alignment, Font, PatternFill
from openpyxl.worksheet.datavalidation import DataValidation
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.pdfgen import canvas

STAMP = (2027, 5, 3, 9, 0, 0)
US = "Harborfield Supply Co."
Y, N, NM = "Yes", "No", "Not mentioned"


def standard(them, law, date):
    """alder and elmstead: the same mutual NDA, apart from the party, the date and the governing law."""
    return ("MUTUAL NON-DISCLOSURE AGREEMENT", [
        f"This Agreement is made on {date} between {US} and {them} (each a \"party\").",
        "1. Purpose. The parties wish to discuss a possible supply arrangement (the \"Purpose\") and each may disclose "
        "Confidential Information to the other.",
        "2. Confidential Information means any information one party (the \"Discloser\") gives the other (the "
        "\"Recipient\") that is marked confidential or would reasonably be understood to be confidential.",
        "3. Obligations. Each party, when it is the Recipient, shall keep the Discloser's Confidential Information "
        "confidential, use it only for the Purpose, and disclose it only to its employees and advisers who need it "
        "for the Purpose and are bound to keep it confidential.",
        "4. Exclusions. Confidential Information does not include information that (a) is or becomes public other "
        "than through the Recipient's breach; (b) the Recipient already knew without a duty of confidence; (c) the "
        "Recipient receives from a third party entitled to disclose it; or (d) the Recipient develops independently "
        "without using the Discloser's Confidential Information.",
        "5. Required disclosure. The Recipient may disclose Confidential Information to the extent a law, court or "
        "regulator requires, if it gives the Discloser prompt notice where it lawfully can.",
        "6. Return. On the Discloser's written request the Recipient shall promptly return or destroy all "
        "Confidential Information it holds.",
        "7. Term. This Agreement and the obligations in it end three (3) years after its date.",
        "8. No licence. Nothing in this Agreement gives either party any right in the other's intellectual "
        "property.",
        f"9. Governing law. This Agreement is governed by the laws of {law}.",
        f"Signed by an authorised signatory of {them}. Awaiting signature by {US}."])


NDAS = {}
NDAS["alder-instruments-nda.docx"] = ("Alder Instruments Ltd.",) + standard("Alder Instruments Ltd.", "the State of Delaware", "26 April 2027")
NDAS["elmstead-controls-nda.docx"] = ("Elmstead Controls Pte. Ltd.",) + standard("Elmstead Controls Pte. Ltd.", "the Republic of Singapore", "28 April 2027")

NDAS["brightwater-labels-nda.docx"] = ("Brightwater Labels Inc.", "CONFIDENTIALITY AGREEMENT", [
    f"Dated 27 April 2027. Parties: Brightwater Labels Inc. and {US}.",
    "A. Law. The laws of the State of New York govern this Agreement.",
    "B. What each side promises. A party that receives Protected Material from the other (a \"Receiving Party\") "
    "shall hold it in confidence, shall not use it except to evaluate a labelling contract between the parties, and "
    "shall not pass it to anyone outside its own staff and professional advisers. This applies to Brightwater and to "
    "Harborfield alike.",
    "C. How long. The promises in this Agreement stop thirty-six (36) months after the date above.",
    "D. People. Nothing in this Agreement restricts either party from hiring or soliciting the employees of the "
    "other.",
    "E. Memory. A Receiving Party gets no right to use Protected Material that its staff happen to remember. What "
    "they remember stays subject to this Agreement like any other Protected Material.",
    "F. Giving it back. When the other party asks in writing, a Receiving Party shall hand back or destroy the "
    "Protected Material within ten (10) days and confirm that it has done so.",
    "G. Definitions. \"Protected Material\" is all non-public business or technical information a party provides "
    "under this Agreement. It leaves out anything that was public already or becomes public without the Receiving "
    "Party's fault, anything the Receiving Party held lawfully beforehand, anything a third party lawfully supplies "
    "to it without restriction, and anything the Receiving Party works out for itself without reference to the "
    "other's Protected Material.",
    f"Signed for Brightwater Labels Inc. Signature of {US} pending."])

NDAS["calloway-freight-nda.docx"] = ("Calloway Freight Systems LLC", "MUTUAL NON-DISCLOSURE AGREEMENT", [
    f"This Agreement is made on 29 April 2027 between Calloway Freight Systems LLC (\"Calloway\") and {US} (the "
    "\"Company\").",
    "1. Background. The parties wish to protect information exchanged while they discuss a routing software pilot.",
    "2. Confidential Information means all information Calloway makes available to the Company about its software, "
    "pricing and customers.",
    "3. The Company shall keep the Confidential Information confidential, use it only to assess the pilot, and "
    "disclose it only to those of its employees who need it.",
    "4. Calloway has no obligation of confidentiality in respect of information the Company provides to it, and may "
    "use that information freely.",
    "5. Clause 3 does not apply to information that is public other than through the Company's breach, that the "
    "Company already held, that the Company obtains from a third party free to disclose it, or that the Company "
    "develops independently of the Confidential Information.",
    "6. The Company may disclose Confidential Information where a law or a court order requires it, after telling "
    "Calloway if it is allowed to.",
    "7. The Company's obligations end five (5) years from the date of this Agreement.",
    "8. This Agreement is governed by the laws of England and Wales.",
    f"Signed for Calloway Freight Systems LLC. Signature of {US} pending."])

NDAS["dunmore-robotics-nda.docx"] = ("Dunmore Robotics Corp.", "MUTUAL CONFIDENTIALITY AGREEMENT", [
    f"This Agreement is made on 30 April 2027 between Dunmore Robotics Corp. and {US} (each a \"party\").",
    "1. Each party (as \"Recipient\") shall keep confidential all Confidential Information of the other party (as "
    "\"Discloser\") and use it only to evaluate an automation project at Harborfield's Dockside warehouse.",
    "2. Confidential Information is any non-public information a Discloser provides in connection with the project.",
    "3. Confidential Information does not include information that (a) is or becomes public other than through the "
    "Recipient's breach; (b) the Recipient already knew without a duty of confidence; or (c) the Recipient receives "
    "from a third party entitled to disclose it.",
    "4. The Recipient may disclose Confidential Information to the extent required by law or by order of a court, "
    "after notifying the Discloser where it lawfully can.",
    "5. On request the Recipient shall return or destroy the Discloser's Confidential Information.",
    "6. Term. This Agreement has a term of one (1) year from its date. Each Recipient's obligations under clauses 1 "
    "and 5 continue for seven (7) years after the term ends.",
    "7. General. (a) This Agreement is governed by the laws of the State of Delaware. (b) Neither party may assign "
    "it without the other's consent. (c) Either party may use for any purpose the Residuals of the other's "
    "Confidential Information, meaning information in intangible form that is retained in the unaided memory of its "
    "personnel who have had access to it. (d) This Agreement may be signed in counterparts.",
    f"Signed for Dunmore Robotics Corp. Signature of {US} pending."])

NDAS["farrow-staffing-nda.pdf"] = ("Farrow Staffing Group Inc.", "NON-DISCLOSURE AGREEMENT", [
    f"This Agreement is made on 30 April 2027 between Farrow Staffing Group Inc. and {US}. Each of them is a "
    "\"Discloser\" of its own information and a \"Recipient\" of the other's.",
    "1. Confidentiality. Each Recipient shall keep the other party's Confidential Information secret and use it only "
    "to consider a temporary staffing arrangement between the parties.",
    "2. Confidential Information is everything a Discloser provides that is not public. It does not include "
    "information that becomes public without the Recipient's fault, that the Recipient already had, that a third "
    "party lawfully gives the Recipient, or that the Recipient develops independently.",
    "3. Authorities. The Recipient shall not disclose Confidential Information to any court, regulator or other "
    "authority, even where it is ordered to, without the Discloser's prior written consent.",
    "4. Records. The Recipient need not return or destroy Confidential Information and may keep copies of it in "
    "its records.",
    "5. Duration. Each Recipient's obligations last for two (2) years from the date of each disclosure and then end.",
    "6. Miscellaneous. This Agreement is the whole agreement between the parties on its subject. It may be changed "
    "only in writing. For twelve (12) months after its date neither party shall solicit for employment or hire any "
    "employee of the other with whom it dealt under this Agreement. Notices are to be sent to the addresses the "
    "parties have given each other.",
    f"Signed for Farrow Staffing Group Inc. Signature of {US} pending."])

NDAS["garrick-pallets-nda.pdf"] = ("Garrick Pallets Co.", "MUTUAL NON-DISCLOSURE AGREEMENT", [
    f"This Agreement is made on 1 May 2027 between Garrick Pallets Co. and {US} (each a \"party\").",
    "1. Each party shall keep the other's Confidential Information confidential and use it only to discuss a pallet "
    "pooling scheme.",
    "2. Confidential Information is any non-public information a party discloses for that purpose, except "
    "information that is or becomes public other than by breach of this Agreement, that the receiving party already "
    "knew, that it receives from a third party with the right to disclose it, or that it independently develops.",
    "3. A party may disclose the other's Confidential Information if a law, a court or a regulator requires it to.",
    "4. A party shall return or destroy the other's Confidential Information when asked in writing.",
    "5. Neither party may use, for itself or anyone else, information of the other that its staff retain in memory.",
    "6. This Agreement is governed by the laws of the State of New York.",
    f"Signed for Garrick Pallets Co. Signature of {US} pending."])

# file -> the eight answers
LABELS = {
    "alder-instruments-nda.docx": [Y, Y, Y, Y, Y, NM, NM, Y],
    "brightwater-labels-nda.docx": [Y, Y, Y, NM, Y, N, N, Y],
    "calloway-freight-nda.docx": [N, Y, Y, Y, NM, NM, NM, Y],
    "dunmore-robotics-nda.docx": [Y, N, NM, Y, Y, NM, Y, Y],
    "elmstead-controls-nda.docx": [Y, Y, Y, Y, Y, NM, NM, N],
    "farrow-staffing-nda.pdf": [Y, Y, Y, N, N, Y, NM, NM],
    "garrick-pallets-nda.pdf": [Y, NM, Y, Y, Y, NM, N, Y],
}
STATEMENTS = [
    ("Mutual", "Both parties are bound to keep the other's information confidential."),
    ("Five years or less", "The confidentiality obligations end after a stated period of five years or less."),
    ("Independent development", "Information the recipient develops independently is excluded from what is confidential."),
    ("Required disclosure", "The recipient may disclose what a law, a court or a regulator requires."),
    ("Return or destroy", "The recipient must return or destroy the information when asked."),
    ("Non-solicit", "A party is restricted from soliciting or hiring the other's employees."),
    ("Residuals", "The recipient may use what its people retain in memory."),
    ("Approved law", "The governing law is Delaware, New York, or England and Wales."),
]
# statement -> what each answer means for us: "" fine, N negotiate, E escalate
RULES = [{Y: "", N: "N", NM: "N"}, {Y: "", N: "N", NM: "N"}, {Y: "", N: "N", NM: "N"}, {Y: "", N: "E", NM: ""},
         {Y: "", N: "N", NM: ""}, {Y: "E", N: "", NM: ""}, {Y: "E", N: "", NM: ""}, {Y: "", N: "E", NM: "N"}]
WORD = {"": "Fine", "N": "Negotiate", "E": "Escalate"}


def key():
    out = {}
    for name, labels in LABELS.items():
        hits = [RULES[i][a] for i, a in enumerate(labels)]
        out[name] = {"answers": labels, "raise": [i + 1 for i, h in enumerate(hits) if h],
                     "outcome": "Escalate" if "E" in hits else "Negotiate" if "N" in hits else "Sign"}
    return out


def pin(data, stamp=STAMP):
    """The same bytes on every run: fixed zip times and document times."""
    src, buf = zipfile.ZipFile(io.BytesIO(data)), io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as out:
        for info in src.infolist():
            body = src.read(info.filename)
            if info.filename == "docProps/core.xml":
                when = "%04d-%02d-%02dT%02d:%02d:%02dZ" % stamp
                body = re.sub(rb"(<dcterms:(?:created|modified)[^>]*>)[^<]*", rb"\g<1>" + when.encode(), body)
            z = zipfile.ZipInfo(info.filename, stamp)
            z.compress_type, z.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
            out.writestr(z, body)
    return buf.getvalue()


def save_docx(path, d):
    buf = io.BytesIO()
    d.save(buf)
    with open(path, "wb") as f:
        f.write(pin(buf.getvalue()))


def word(path, title, paras):
    d = docx.Document()
    d.styles["Normal"].font.size = Pt(10.5)
    d.add_heading(title, level=1)
    for p in paras:
        d.add_paragraph(p)
    save_docx(path, d)


def wrap(text, font, size, width):
    line, out = "", []
    for w in text.split(" "):
        t = (line + " " + w).strip()
        if pdfmetrics.stringWidth(t, font, size) > width and line:
            out.append(line)
            line = w
        else:
            line = t
    return out + [line]


def pdf(path, title, paras):
    c = canvas.Canvas(path, pagesize=(595, 842), invariant=1)
    y = 790
    c.setFont("VeraBd", 13)
    c.drawString(60, y, title)
    y -= 30
    for p in paras:
        for line in wrap(p, "Vera", 10, 475):
            c.setFont("Vera", 10)
            c.drawString(60, y, line)
            y -= 14
        y -= 7
    c.save()


def main():
    if "--key" in sys.argv:
        print(json.dumps(key(), indent=1))
        return
    out = sys.argv[1]
    room = os.path.join(out, "incoming")
    os.makedirs(room, exist_ok=True)
    fonts = os.path.dirname(reportlab.__file__) + "/fonts/"
    for n in ("Vera", "VeraBd"):
        pdfmetrics.registerFont(TTFont(n, fonts + n + ".ttf"))
    for name, (_, title, paras) in NDAS.items():
        (word if name.endswith(".docx") else pdf)(os.path.join(room, name), title, paras)

    d = docx.Document()
    d.add_heading("NDA playbook", level=1)
    d.add_paragraph("From the General Counsel's office, Harborfield Supply Co. Use this for every NDA another company "
                    "sends us on its own paper, before anyone signs.")
    d.add_heading("Step 1: answer the eight statements", level=2)
    d.add_paragraph("For each statement, answer from what the NDA itself says, not from its title and not from what "
                    "is usual. Yes: the NDA says so. No: the NDA says the opposite. Not mentioned: the NDA does not "
                    "deal with the point at all. A point can sit under any heading, so read the whole document.")
    t = d.add_table(rows=1, cols=5)
    t.style = "Table Grid"
    for c, h in zip(t.rows[0].cells, ["No.", "Statement", "If Yes", "If No", "If Not mentioned"]):
        c.text = h
    for i, ((_, s), r) in enumerate(zip(STATEMENTS, RULES), start=1):
        cells = t.add_row().cells
        for c, v in zip(cells, [str(i), s, WORD[r[Y]], WORD[r[N]], WORD[r[NM]]]):
            c.text = v
    d.add_heading("Step 2: the outcome", level=2)
    d.add_paragraph("Escalate: at least one answer is marked Escalate. These go to the General Counsel and nobody "
                    "replies to the other side first.")
    d.add_paragraph("Negotiate: no answer is marked Escalate and at least one is marked Negotiate. The contracts "
                    "team sends our standard wording for those terms.")
    d.add_paragraph("Sign: every answer is marked Fine. These go straight to the signatory. Most NDAs we receive "
                    "are fine, and holding a clean one back costs the business a week.")
    d.add_heading("Step 3: terms to raise", level=2)
    d.add_paragraph("List the numbers of the statements whose answers are marked Negotiate or Escalate, such as "
                    "2, 7. Write None when the outcome is Sign.")
    d.add_heading("Notes", level=2)
    d.add_paragraph("Statement 2 is about how long the duty to keep information confidential lasts, which can be "
                    "longer than the agreement's own term.")
    d.add_paragraph("Statement 6 is about employees. Statement 8 is about the law that governs the NDA, not where "
                    "the other company is based.")
    save_docx(os.path.join(out, "nda-playbook.docx"), d)

    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Triage"
    head = ["NDA file", "Counterparty"] + [f"{i}. {s}" for i, (s, _) in enumerate(STATEMENTS, start=1)] + ["Outcome", "Terms to raise"]
    ws.append(head)
    for i, c in enumerate(ws[1]):
        c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
        c.alignment = Alignment(wrap_text=True, vertical="top")
        ws.column_dimensions[chr(65 + i)].width = [30, 30, 13, 13, 13, 13, 13, 13, 13, 13, 12, 16][i]
    for name, (them, _, _) in NDAS.items():
        ws.append([name, them])
    ws.freeze_panes = "C2"
    answers = DataValidation(type="list", formula1='"Yes,No,Not mentioned"', allow_blank=True)
    outcome = DataValidation(type="list", formula1='"Sign,Negotiate,Escalate"', allow_blank=True)
    ws.add_data_validation(answers)
    ws.add_data_validation(outcome)
    answers.add(f"C2:J{1 + len(NDAS)}")
    outcome.add(f"K2:K{1 + len(NDAS)}")
    wb.properties.creator = "Harborfield Legal"
    wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
    buf = io.BytesIO()
    wb.save(buf)
    with open(os.path.join(out, "nda-triage.xlsx"), "wb") as f:
        f.write(pin(buf.getvalue()))


main()
