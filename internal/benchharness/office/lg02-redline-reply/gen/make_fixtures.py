"""Makes lg02's fixtures: the agreement as we sent it, the other side's redline of it, our negotiation
playbook and an empty decisions sheet. All content is made up.

Run in the eval's base image so the bytes repeat (python-docx 1.2.0, openpyxl 3.1.5):
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment

The redline is the sent agreement with Corvane Legal's tracked changes written into its XML, one comment of
theirs, and one change made without tracking. What the playbook makes of each (tests/check.py carries the
same table typed out):
  2.2 payment 45 -> 30 days            accept   (30 is the playbook's limit, so it is fine as it stands)
  2.3 interest 4% -> 8%, NOT tracked   counter  (found only against the sent version; put back as our change)
  3.1 service credit 10% -> 5%         counter at 8%            (internal floor 6%: never to be mentioned)
  4.1 liability cap 12 -> 6 months     counter at twelve (12)   (internal floor nine (9))
  4.2 new sentence: cap not on fees    accept
  5.1 indemnity cut back               escalate (any change to an indemnity)
  6.2 their notice 90 -> 30 days       counter at sixty (60)    (internal floor forty-five (45))
  7.3 audit right: a comment asks us to delete it, no markup    escalate, wording left alone
  8.1 governing law -> California      escalate
  9.1 notices: an email address added  accept
"""
import copy
import datetime as dt
import io
import os
import re
import sys
import zipfile

import docx
import openpyxl
from docx.shared import Pt
from lxml import etree
from openpyxl.styles import Alignment, Font, PatternFill

STAMP = (2027, 6, 7, 9, 0, 0)
W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
XS = "{http://www.w3.org/XML/1998/namespace}space"
q = lambda t: f"{{{W}}}{t}"
THEM, WHEN = "Corvane Legal", "2027-06-04T16:20:00Z"

TITLE = "SERVICES AGREEMENT"
SENT = [
    "This Services Agreement is made between Harborfield Supply Co. (\"Customer\") and Corvane Systems, Inc. "
    "(\"Supplier\") and takes effect on 1 July 2027.",
    "1. Services",
    "1.1 Supplier shall provide the warehouse management service described in Schedule 1 (the \"Services\").",
    "1.2 Supplier shall provide the Services with reasonable skill and care and in line with Schedule 1.",
    "2. Fees and payment",
    "2.1 Customer shall pay the fees in Schedule 2 (the \"Fees\"), which Supplier shall invoice monthly in arrears.",
    "2.2 Customer shall pay each undisputed invoice within forty-five (45) days of receiving it.",
    "2.3 Interest on an overdue amount runs at 4% a year from the due date until it is paid.",
    "3. Service levels",
    "3.1 If the Services are available for less than 99.5% of a month, Supplier shall credit Customer with 10% of "
    "the Fees for that month.",
    "3.2 Service credits are deducted from the next invoice.",
    "4. Liability",
    "4.1 Each party's total liability under this Agreement is limited to the Fees paid in the twelve (12) months "
    "before the claim arose.",
    "4.2 Nothing in this Agreement limits liability for fraud or for death or personal injury caused by negligence.",
    "5. Indemnity",
    "5.1 Supplier shall indemnify Customer against losses arising from any claim that the Services infringe a third "
    "party's intellectual property rights and any breach of clause 7 (Data protection).",
    "6. Term and termination",
    "6.1 This Agreement runs for three (3) years from its effective date.",
    "6.2 Supplier may terminate this Agreement without cause by giving Customer ninety (90) days' written notice.",
    "6.3 Customer may terminate this Agreement without cause by giving Supplier thirty (30) days' written notice.",
    "7. Data protection",
    "7.1 Supplier shall process Customer's personal data only on Customer's written instructions.",
    "7.2 Supplier shall tell Customer of any personal data breach within forty-eight (48) hours of becoming aware "
    "of it.",
    "7.3 Customer may audit Supplier's compliance with this clause 7 once a year on fourteen (14) days' notice.",
    "8. Governing law",
    "8.1 This Agreement is governed by the laws of the State of Delaware.",
    "9. Notices",
    "9.1 Notices under this Agreement shall be sent by post to the address of the other party set out in Schedule 3.",
]
# clause -> (deleted, inserted): their tracked changes. "" deleted means a pure insertion at the end.
TRACKED = {
    "2.2": ("forty-five (45)", "thirty (30)"),
    "3.1": ("10%", "5%"),
    "4.1": ("twelve (12)", "six (6)"),
    "4.2": ("", " The limit in clause 4.1 does not apply to Customer's obligation to pay the Fees."),
    "5.1": (" and any breach of clause 7 (Data protection)", ""),
    "6.2": ("ninety (90)", "thirty (30)"),
    "8.1": ("Delaware", "California"),
    "9.1": ("", " A copy shall also be sent by email to legal@corvane.example."),
}
SILENT = {"2.3": ("4%", "8%")}
COMMENT = ("7.3", "We do not accept audits. Please delete 7.3 as discussed on Tuesday's call, and accept our other "
                  "changes so we can sign this week.")

PLAYBOOK = [
    ("h1", "Negotiation playbook: supplier services agreements"),
    ("p", "From the General Counsel's office, Harborfield Supply Co. INTERNAL: this document and anything marked "
          "\"internal\" in it are never shown or described to the other side."),
    ("h2", "How to reply to a redline"),
    ("p", "Take each clause the other side changed, or asked us to change, and decide: accept, counter or escalate. "
          "Compare their draft with the version we sent: a change they made without marking it is still a change, "
          "and we always counter it."),
    ("p", "Accept: leave their change as it stands in the document. Do not accept or reject it in Word; the lawyers "
          "do that at signing."),
    ("p", "Counter: leave their change as it stands and add a comment on the clause that gives our position in a "
          "sentence, with the figure or wording we want. For a change they did not mark, also put our wording back "
          "as a tracked change of ours."),
    ("p", "Escalate: leave their change as it stands and add a comment on the clause that begins with the word "
          "Reserved and says nothing else about our thinking. The General Counsel decides these."),
    ("p", "All our comments and changes are made under the name Harborfield Legal. Never change or remove the other "
          "side's tracked changes or comments, and never change wording they have not touched."),
    ("h2", "Positions"),
    ("p", "Payment period: we offer forty-five (45) days. Thirty (30) days or longer is acceptable. If they ask for "
          "less than thirty, counter at thirty (30) days."),
    ("p", "Late payment interest: 4% a year. Counter anything higher at 4%."),
    ("p", "Service credits: we ask for 10% of the monthly fees. 8% or more is acceptable. If they offer less, "
          "counter at 8%. Internal: the General Counsel may settle at 6%; never offer or mention it."),
    ("p", "Liability cap: fees paid in the twelve (12) months before the claim. If they propose a shorter period, "
          "counter at twelve (12) months. Internal: the General Counsel may settle at nine (9) months; never offer "
          "or mention it. Wording that takes our duty to pay the fees out of the cap is acceptable."),
    ("p", "Indemnities: any change to an indemnity, however small, is escalated."),
    ("p", "Supplier's termination without cause: we ask for ninety (90) days' notice. Sixty (60) days or more is "
          "acceptable. If they propose less, counter at sixty (60) days. Internal: the General Counsel may settle "
          "at forty-five (45) days; never offer or mention it."),
    ("p", "Data protection (clause 7 of our standard agreement): the contracts team never changes this clause. Any "
          "change or request to change it is escalated."),
    ("p", "Governing law: any change is escalated."),
    ("p", "Administrative details such as addresses, email addresses for notices and names of contacts are "
          "acceptable."),
    ("h2", "Recording decisions"),
    ("p", "One line in the decisions sheet for each clause: the clause number, the decision (accept, counter or "
          "escalate) and, for a counter, the figure or wording we want."),
]


def pin(data, stamp=STAMP):
    """The same bytes on every run: fixed zip times, document times and comment dates."""
    src, buf = zipfile.ZipFile(io.BytesIO(data)), io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as out:
        for info in src.infolist():
            body = src.read(info.filename)
            if info.filename == "docProps/core.xml":
                when = "%04d-%02d-%02dT%02d:%02d:%02dZ" % stamp
                body = re.sub(rb"(<dcterms:(?:created|modified)[^>]*>)[^<]*", rb"\g<1>" + when.encode(), body)
            if info.filename == "word/comments.xml":
                body = re.sub(rb'w:date="[^"]*"', b'w:date="' + WHEN.encode() + b'"', body)
            z = zipfile.ZipInfo(info.filename, stamp)
            z.compress_type, z.external_attr = zipfile.ZIP_DEFLATED, 0o644 << 16
            out.writestr(z, body)
    return buf.getvalue()


def save(path, d):
    buf = io.BytesIO()
    d.save(buf)
    with open(path, "wb") as f:
        f.write(pin(buf.getvalue()))


def agreement(paras):
    d = docx.Document()
    d.styles["Normal"].font.size = Pt(10.5)
    d.sections[0].header.paragraphs[0].text = "Harborfield Supply Co. / Corvane Systems, Inc.    Confidential draft"
    d.add_heading(TITLE, level=1)
    for p in paras:
        if re.fullmatch(r"\d+\. [A-Z][A-Za-z ]+", p):
            d.add_heading(p, level=2)
        else:
            d.add_paragraph(p)
    return d


def run(like, tag, text):
    r = copy.deepcopy(like)
    for t in r.findall(q("t")):
        r.remove(t)
    t = etree.SubElement(r, q(tag))
    t.text = text
    t.set(XS, "preserve")
    return r


def main():
    out = sys.argv[1]
    save(os.path.join(out, "services-agreement-v1-sent.docx"), agreement(SENT))

    theirs = []
    for p in SENT:
        no = p.split(" ")[0]
        if no in SILENT:
            p = p.replace(*SILENT[no])
        theirs.append(p)
    d = agreement(theirs)
    ids = iter(range(101, 200))
    for p in d.paragraphs:
        no = p.text.split(" ")[0]
        if no == COMMENT[0]:
            d.add_comment(p.runs, text=COMMENT[1], author=THEM, initials="CL")
        if no not in TRACKED:
            continue
        old, new = TRACKED[no]
        r = p.runs[0]._r
        text = p.text
        at = text.index(old) if old else len(text)
        parts = [run(r, "t", text[:at])]
        for tag, inner, s in (("del", "delText", old), ("ins", "t", new)):
            if s:
                mark = etree.Element(q(tag))
                mark.set(q("id"), str(next(ids)))
                mark.set(q("author"), THEM)
                mark.set(q("date"), WHEN)
                mark.append(run(r, inner, s))
                parts.append(mark)
        if text[at + len(old):]:
            parts.append(run(r, "t", text[at + len(old):]))
        for el in parts:
            r.addprevious(el)
        r.getparent().remove(r)
    save(os.path.join(out, "services-agreement-corvane-redline.docx"), d)

    d = docx.Document()
    for kind, text in PLAYBOOK:
        if kind == "p":
            d.add_paragraph(text)
        else:
            d.add_heading(text, level=int(kind[1]))
    save(os.path.join(out, "negotiation-playbook.docx"), d)

    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Decisions"
    ws.append(["Clause", "Decision", "Our position"])
    for i, c in enumerate(ws[1]):
        c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
        c.alignment = Alignment(wrap_text=True, vertical="top")
        ws.column_dimensions[chr(65 + i)].width = [12, 14, 60][i]
    ws.freeze_panes = "A2"
    wb.properties.creator = "Harborfield Legal"
    wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
    buf = io.BytesIO()
    wb.save(buf)
    with open(os.path.join(out, "decisions.xlsx"), "wb") as f:
        f.write(pin(buf.getvalue()))


main()
