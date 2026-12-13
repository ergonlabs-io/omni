"""Makes lg01's fixtures: the data room (sixteen .docx and .pdf files), register-guide.docx and the empty
register.xlsx. All content is made up: the parties, the agreement numbers, the dates and the amounts.

Run in the eval's base image so the bytes repeat (python-docx 1.2.0, openpyxl 3.1.5, reportlab 5.1.0):
    docker run --rm -v <task dir>:/task omni-docbench-base:arm64 python3 -I /task/gen/make_fixtures.py /task/environment
With --key it prints the register the check expects, worked out from the facts below by the guide's rules,
and writes nothing. tests/check.py carries that table typed out, so a change here has to be copied there.

Eight agreements are in force on 15 March 2027. The traps:
  - Northgate: Amendment 1 (a PDF) makes the first term four years, the notice 60 days and the minimum 150,000.
  - Pellam: the first term ended in June 2026, so the term running now is the renewal to 30 June 2027.
  - Quillon: the 2024 agreement is replaced by the restated one of 2026, which has another number and other terms.
  - Brenmoor: two amendments, one for the fee and a later letter for the notice; it has also renewed once.
  - Lumenway: the start is the later of two signature dates, the notice is in months and the charge is monthly.
  - Sable: a lease that does not renew by itself; the date that matters is the last day to take up the option.
  - Rasko: an NDA with no renewal and no notice, where the right answer is "None".
  - Ivywell (ended by our letter), Oakhurst (an unsigned draft) and Tarn Valley (expired) are not in force.
  - Every agreement also has a 30-day period to cure a breach, which is not a notice of non-renewal.
  - Three deadlines fall on a weekend and move to the Friday before.
"""
import calendar
import datetime as dt
import io
import json
import os
import re
import sys
import zipfile

import docx
import openpyxl
import reportlab
from docx.shared import Pt
from openpyxl.styles import Alignment, Font, PatternFill
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.pdfgen import canvas

STAMP = (2027, 3, 12, 9, 0, 0)
US = "Harborfield Supply Co."
D = dt.date


def long(d):
    return f"{d.day} {calendar.month_name[d.month]} {d.year}"


def cure(n):
    return (f"{n} Either party may terminate this Agreement at once by written notice if the other commits a material "
            "breach and does not remedy it within thirty (30) days of a written notice describing the breach.")


def boiler(n, law="the State of Delaware"):
    return [f"{n}.1 Each party shall keep the other's confidential information confidential and use it only to "
            "perform this Agreement.",
            f"{n}.2 Neither party may assign this Agreement without the other's written consent, which shall not be "
            "unreasonably withheld.",
            f"{n}.3 This Agreement is governed by the laws of {law}."]


def signed(them, a, b=None):
    b = b or a
    return ["Signed for and on behalf of the parties:",
            f"{US}: /s/ Dana Whitlock, Chief Operating Officer. Date: {long(a)}",
            f"{them}: /s/ Authorised signatory. Date: {long(b)}"]


# file name -> (title, [paragraphs]). The clause that sets the notice is written once here and found
# again by the solution and the check in the files themselves.
DOCS = {}

DOCS["northgate-supply-agreement.docx"] = ("SUPPLY AGREEMENT", [
    "Agreement No. HS-2025-014",
    f"This Supply Agreement is made between {US} (\"Buyer\") and Northgate Fasteners Inc. (\"Supplier\") and takes "
    "effect on 1 March 2025 (the \"Effective Date\").",
    "1. Supply",
    "1.1 Supplier shall supply the fasteners listed in Schedule 1 to Buyer's orders at the prices in Schedule 2.",
    "1.2 Buyer shall purchase Products with a total price of at least USD 120,000 in each Contract Year (the "
    "\"Minimum Purchase\"). A Contract Year is each period of twelve months starting on the Effective Date or its "
    "anniversary.",
    "2. Term",
    "2.1 This Agreement starts on the Effective Date and continues for an initial term of three (3) years.",
    "2.2 After the initial term this Agreement renews automatically for successive periods of one (1) year, unless "
    "either party gives the other written notice of non-renewal at least ninety (90) days before the end of the "
    "then-current term.",
    cure("2.3"),
    "3. Payment",
    "3.1 Buyer shall pay each undisputed invoice within thirty (30) days of receipt.",
    "4. General"] + boiler(4) + signed("Northgate Fasteners Inc.", D(2025, 2, 20)))

DOCS["northgate-amendment-1.pdf"] = ("AMENDMENT No. 1 TO SUPPLY AGREEMENT", [
    "Amendment No. 1 to Agreement No. HS-2025-014",
    f"This Amendment is made on 10 November 2026 between {US} (\"Buyer\") and Northgate Fasteners Inc. "
    "(\"Supplier\") and amends the Supply Agreement between them that took effect on 1 March 2025 (the "
    "\"Agreement\").",
    "1. In clause 2.1 of the Agreement, \"three (3) years\" is replaced by \"four (4) years\".",
    "2. Clause 2.2 of the Agreement is replaced in full by the following:",
    "\"2.2 After the initial term this Agreement renews automatically for successive periods of one (1) year, "
    "unless either party gives the other written notice of non-renewal at least sixty (60) days before the end "
    "of the then-current term.\"",
    "3. In clause 1.2 of the Agreement, \"USD 120,000\" is replaced by \"USD 150,000\", starting with the Contract "
    "Year that begins on 1 March 2027.",
    "4. Everything else in the Agreement stays as it is. If this Amendment and the Agreement differ, this Amendment "
    "prevails."] + signed("Northgate Fasteners Inc.", D(2026, 11, 10)))

DOCS["pellam-packaging-supply-terms.pdf"] = ("PACKAGING SUPPLY TERMS", [
    "Agreement No. HS-2024-022",
    f"These terms are agreed between {US} (\"Customer\") and Pellam Packaging LLC (\"Pellam\"). Start date: "
    "1 July 2024.",
    "1. Pellam shall supply cartons and mailers to Customer's orders at the prices in the current price list. "
    "Customer makes no commitment to buy any minimum quantity or value.",
    "2. Term and renewal",
    "2.1 These terms apply for a first term of two (2) years from the start date.",
    "2.2 At the end of the first term and of each renewal term, these terms renew for a further twelve (12) months "
    "unless one party has told the other in writing, not less than thirty (30) days before the term ends, that it "
    "does not wish to renew.",
    cure("2.3"),
    "3. Customer shall pay invoices within forty-five (45) days of the invoice date.",
    "4. General"] + boiler(4) + signed("Pellam Packaging LLC", D(2024, 6, 24)))

DOCS["quillon-freight-services-2024.docx"] = ("FREIGHT SERVICES AGREEMENT", [
    "Agreement No. HS-2024-007",
    f"This Freight Services Agreement is made between {US} (\"Shipper\") and Quillon Freight Ltd. (\"Carrier\") and "
    "takes effect on 1 April 2024.",
    "1. Carrier shall carry Shipper's goods on the lanes in Schedule 1 at the rates in Schedule 2. Shipper shall "
    "tender freight with charges of at least USD 30,000 in each year of the term.",
    "2. Term",
    "2.1 This Agreement runs for three (3) years from its effective date.",
    "2.2 It then renews automatically for periods of one (1) year unless either party gives written notice of "
    "non-renewal at least thirty (30) days before the end of the current term.",
    cure("2.3"),
    "3. General"] + boiler(3) + signed("Quillon Freight Ltd.", D(2024, 3, 22)))

DOCS["quillon-freight-services-restated.docx"] = ("AMENDED AND RESTATED FREIGHT SERVICES AGREEMENT", [
    "Agreement No. HS-2026-031",
    f"This Amended and Restated Freight Services Agreement is made between {US} (\"Shipper\") and Quillon Freight "
    "Ltd. (\"Carrier\") and takes effect on 1 May 2026 (the \"Restatement Date\").",
    "1. Earlier agreement. From the Restatement Date this Agreement supersedes and replaces in its entirety the "
    "Freight Services Agreement No. HS-2024-007 between the parties, which has no further effect.",
    "2. Services. Carrier shall carry Shipper's goods on the lanes in Schedule 1 at the rates in Schedule 2. Shipper "
    "shall tender freight with charges of at least USD 48,000 in each year of the term.",
    "3. Term",
    "3.1 This Agreement runs for two (2) years from the Restatement Date.",
    "3.2 It then renews automatically for periods of one (1) year unless either party gives written notice of "
    "non-renewal at least sixty (60) days before the end of the current term.",
    cure("3.3"),
    "4. General"] + boiler(4) + signed("Quillon Freight Ltd.", D(2026, 4, 27)))

DOCS["corvane-subscription-order.pdf"] = ("SOFTWARE SUBSCRIPTION ORDER", [
    "Order No. HS-2026-044",
    f"Customer: {US}. Provider: Corvane Systems, Inc. This Order is the whole agreement for the subscription below.",
    "Subscription: Corvane Warehouse Suite, 40 named users.",
    "Subscription start date: 14 October 2026.",
    "Subscription fee: USD 36,000 for each Subscription Term, invoiced in advance.",
    "1. Subscription Term. The first Subscription Term is twelve (12) months from the subscription start date.",
    "2. Renewal. The subscription renews for further Subscription Terms of twelve (12) months each unless Customer "
    "or Provider gives written notice of non-renewal no later than forty-five (45) days before the end of the "
    "Subscription Term then running.",
    "3. Fee changes. Provider may raise the fee for a renewal Subscription Term by no more than 5% on thirty (30) "
    "days' written notice.",
    cure("4."),
    "5. General"] + boiler(5) + signed("Corvane Systems, Inc.", D(2026, 10, 6)))

DOCS["sable-warehouse-lease.docx"] = ("WAREHOUSE LEASE", [
    "Agreement No. HS-2025-003",
    f"This Lease is made between Sable Property Holdings LP (\"Landlord\") and {US} (\"Tenant\") for Unit 4, "
    "Dockside Trade Park.",
    "1. Term. The term of this Lease is five (5) years starting on 17 September 2025 (the \"Commencement Date\"). "
    "This Lease does not renew automatically and ends on the last day of the term.",
    "2. Rent. Tenant shall pay rent of USD 96,000 a year in equal monthly instalments in advance.",
    "3. Option to extend. Tenant may extend the term once, for a further three (3) years at the market rent, by "
    "giving Landlord written notice not less than six (6) months before the last day of the term.",
    cure("4."),
    "5. General"] + boiler(5) + signed("Sable Property Holdings LP", D(2025, 8, 29)))

DOCS["rasko-tools-nda.docx"] = ("MUTUAL NON-DISCLOSURE AGREEMENT", [
    "Agreement No. HS-2026-009",
    f"This Agreement is made on 12 January 2026 between {US} and Rasko Tools GmbH, and takes effect on that date.",
    "1. Each party may disclose confidential information to the other to assess a possible tooling programme, and "
    "the party receiving it shall keep it confidential and use it only for that purpose.",
    "2. This Agreement lasts for two (2) years from its date and then ends. It is not renewed or extended except by "
    "a document signed by both parties.",
    "3. No payment is due from either party under this Agreement.",
    "4. This Agreement is governed by the laws of the State of Delaware."] + signed("Rasko Tools GmbH", D(2026, 1, 12)))

DOCS["brenmoor-lift-maintenance.docx"] = ("LIFT MAINTENANCE AGREEMENT", [
    "Agreement No. HS-2026-012",
    f"This Agreement is made between {US} (\"Customer\") and Brenmoor Lifts Ltd. (\"Brenmoor\") and takes effect on "
    "1 February 2026.",
    "1. Brenmoor shall inspect and maintain the three goods lifts at Customer's Dockside warehouse each quarter.",
    "2. Fee. Customer shall pay an annual fee of USD 18,000, invoiced quarterly in arrears.",
    "3. Term",
    "3.1 This Agreement runs for one (1) year from its effective date and then renews automatically for further "
    "periods of one (1) year each.",
    "3.2 Either party may stop a renewal by giving the other written notice at least sixty (60) days before the end "
    "of the term then running.",
    cure("3.3"),
    "4. General"] + boiler(4) + signed("Brenmoor Lifts Ltd.", D(2026, 1, 26)))

DOCS["brenmoor-amendment-1.docx"] = ("AMENDMENT No. 1", [
    "Amendment No. 1 to Agreement No. HS-2026-012",
    f"Made on 3 August 2026 between {US} (\"Customer\") and Brenmoor Lifts Ltd. (\"Brenmoor\").",
    "1. A fourth goods lift is added to the lifts Brenmoor maintains.",
    "2. From 1 September 2026 the annual fee in clause 2 of the Agreement is USD 19,500 in place of USD 18,000.",
    "3. Nothing else in the Agreement changes."] + signed("Brenmoor Lifts Ltd.", D(2026, 8, 3)))

DOCS["brenmoor-letter-jan-2027.pdf"] = ("BRENMOOR LIFTS LTD.", [
    "11 January 2027",
    f"To: {US}, attention Dana Whitlock",
    "Agreement No. HS-2026-012: second amendment",
    "As agreed on our call, this letter is Amendment No. 2 to the Lift Maintenance Agreement between us.",
    "Clause 3.2 of the Agreement is replaced by: \"3.2 Either party may stop a renewal by giving the other written "
    "notice at least ninety (90) days before the end of the term then running.\"",
    "The Agreement as changed by Amendment No. 1 otherwise continues, including the annual fee set there.",
    "Please countersign to confirm.",
    "Brenmoor Lifts Ltd.: /s/ Authorised signatory. Date: 11 January 2027",
    f"Agreed, {US}: /s/ Dana Whitlock, Chief Operating Officer. Date: 13 January 2027"])

DOCS["lumenway-telecom-services.pdf"] = ("BUSINESS CONNECTIVITY SERVICES AGREEMENT", [
    "Agreement No. HS-2025-027",
    f"Between Lumenway Telecom Corp. (\"Lumenway\") and {US} (\"Customer\").",
    "1. Definitions. \"Effective Date\" means the date on which the last of the two parties signs this Agreement, as "
    "shown beside the signatures below.",
    "2. Services. Lumenway shall provide the fibre and voice services in the Service Schedule to Customer's two "
    "sites.",
    "3. Charges. Customer shall pay a minimum charge of USD 2,400 for each month of the term, whatever its usage.",
    "4. Term",
    "4.1 The initial term is thirty-six (36) months from the Effective Date.",
    "4.2 This Agreement then renews automatically for successive terms of twelve (12) months unless either party "
    "gives written notice of non-renewal at least three (3) months before the end of the term then in effect.",
    cure("4.3"),
    "5. General"] + boiler(5) + signed("Lumenway Telecom Corp.", D(2025, 9, 15), D(2025, 9, 9)))

DOCS["ivywell-cleaning-services.docx"] = ("CLEANING SERVICES AGREEMENT", [
    "Agreement No. HS-2025-018",
    f"This Agreement is made between {US} (\"Customer\") and Ivywell Facilities Ltd. (\"Ivywell\") and takes effect "
    "on 1 June 2025.",
    "1. Ivywell shall clean Customer's offices and warehouse each working day for a fee of USD 27,600 a year.",
    "2. Term",
    "2.1 This Agreement runs for one (1) year and then renews automatically for further periods of one (1) year "
    "unless either party gives written notice of non-renewal at least sixty (60) days before the end of the "
    "current term.",
    "2.2 Customer may also terminate this Agreement at any time by giving sixty (60) days' written notice.",
    cure("2.3"),
    "3. General"] + boiler(3) + signed("Ivywell Facilities Ltd.", D(2025, 5, 27)))

DOCS["ivywell-letter-nov-2026.pdf"] = (US.upper(), [
    "20 November 2026",
    "To: Ivywell Facilities Ltd.",
    "Agreement No. HS-2025-018: notice of termination",
    "Under clause 2.2 of the Cleaning Services Agreement between us we give you notice that the Agreement will "
    "terminate on 31 January 2027. No services are to be provided after that date.",
    "Please confirm receipt.",
    f"{US}: /s/ Dana Whitlock, Chief Operating Officer",
    "Received and acknowledged, Ivywell Facilities Ltd.: /s/ Authorised signatory. Date: 24 November 2026"])

DOCS["oakhurst-print-services-draft.docx"] = ("PRINT SERVICES AGREEMENT", [
    "DRAFT 3 - FOR DISCUSSION ONLY - NOT SIGNED",
    "Agreement No. HS-2027-[to be assigned]",
    f"This Agreement is made between {US} (\"Customer\") and Oakhurst Print Works LLC (\"Oakhurst\") and takes "
    "effect on [1 April 2027].",
    "1. Oakhurst shall print Customer's catalogues and labels. Customer shall order print with a value of at least "
    "USD 40,000 in each year.",
    "2. Term",
    "2.1 This Agreement runs for two (2) years and then renews automatically for periods of one (1) year unless "
    "either party gives written notice of non-renewal at least ninety (90) days before the end of the current term.",
    cure("2.2"),
    "3. General"] + boiler(3) + ["Signed for and on behalf of the parties:", f"{US}: ____________________ Date: ________",
                                 "Oakhurst Print Works LLC: ____________________ Date: ________"])

DOCS["tarn-valley-consulting.pdf"] = ("CONSULTING AGREEMENT", [
    "Agreement No. HS-2024-015",
    f"Between {US} (\"Client\") and Tarn Valley Consulting LLP (\"Consultant\").",
    "1. Consultant shall review Client's warehouse layout and report as set out in the Statement of Work, for fees "
    "of USD 52,000 a year.",
    "2. Term. This Agreement starts on 1 January 2025 and expires on 31 December 2026. It does not renew. It may be "
    "extended only by a document signed by both parties before it expires.",
    cure("3."),
    "4. General"] + boiler(4) + signed("Tarn Valley Consulting LLP", D(2024, 12, 16)))

GUIDE = [
    ("h", "Contract register: how we fill it in"),
    ("p", "From the General Counsel's office, Harborfield Supply Co. These rules apply to every register we keep."),
    ("h", "Which agreements go in"),
    ("p", "One row for each agreement that is in force on the as-of date. Leave out drafts that were never signed, "
          "agreements that a later agreement has replaced, and agreements that have expired or been terminated "
          "before the as-of date. An amendment is not a row of its own: it changes the row of the agreement it "
          "amends, and where two amendments touch the same term the later one counts."),
    ("h", "The columns"),
    ("p", "Agreement No.: the number printed on the agreement, such as HS-2025-014."),
    ("p", "Counterparty: the other party's name."),
    ("p", "Effective date: the day the agreement itself took effect. An amendment does not change it."),
    ("p", "Current term end: the last day of the term that is running on the as-of date, counting any automatic "
          "renewals that have already happened. A term of one year that starts on 1 March 2025 ends on 28 February "
          "2026, not on 1 March."),
    ("p", "Auto-renews: Yes if the agreement renews by itself unless someone gives notice, otherwise No. An option "
          "that we have to take up is No."),
    ("p", "Notice period: the notice needed to stop the next renewal, or to take up an option to extend, as the "
          "agreement now reads, written like 60 days or 3 months. None if there is neither."),
    ("p", "Notice deadline: the last day on which that notice can be given for the term now running. Count the "
          "notice period back from the current term end: for days, that many days earlier; for months, the same day "
          "of the month that many months earlier. If the day you reach is a Saturday or a Sunday, use the Friday "
          "before it. Leave it empty if there is no notice period."),
    ("p", "Minimum annual commitment (USD): what we are bound to pay or buy in a year under the agreement as it now "
          "reads, whether it is called a fee, rent, a minimum purchase or a minimum charge. A monthly amount is "
          "multiplied by twelve. 0 if we are not bound to any amount."),
    ("p", "Notice clause: the sentence that sets the notice period, copied word for word from the document that "
          "now governs it. If an amendment replaced the clause, copy it from the amendment. None if there is no "
          "notice period."),
    ("p", "Source file: the name of the file the notice clause was copied from. None if there is no notice clause."),
    ("h", "Dates"),
    ("p", "Enter dates as dates, or write them as 2027-03-15."),
]

HEAD = ["Agreement No.", "Counterparty", "Effective date", "Current term end", "Auto-renews", "Notice period",
        "Notice deadline", "Minimum annual commitment (USD)", "Notice clause", "Source file"]
WIDTHS = [16, 28, 14, 16, 12, 14, 15, 20, 70, 34]
AS_OF = D(2027, 3, 15)


def back(end, n, unit, friday=True):
    if unit == "day":
        d = end - dt.timedelta(days=n)
    else:
        m = end.month - n
        y = end.year + (m - 1) // 12
        d = D(y, (m - 1) % 12 + 1, end.day)
    while friday and d.weekday() >= 5:
        d -= dt.timedelta(days=1)
    return d


def term_end(start, first_months, renew_months):
    def plus(d, months):
        m = d.month - 1 + months
        return D(d.year + m // 12, m % 12 + 1, d.day)
    end = plus(start, first_months)
    while renew_months and end - dt.timedelta(days=1) < AS_OF:
        end = plus(end, renew_months)
    return end - dt.timedelta(days=1)


# number, counterparty, start, first term (months), renewal (months, 0 none), notice (n, unit), commitment, governing file
FACTS = [
    ("HS-2025-014", "Northgate Fasteners Inc.", D(2025, 3, 1), 48, 12, (60, "day"), 150000, "northgate-amendment-1.pdf"),
    ("HS-2024-022", "Pellam Packaging LLC", D(2024, 7, 1), 24, 12, (30, "day"), 0, "pellam-packaging-supply-terms.pdf"),
    ("HS-2026-031", "Quillon Freight Ltd.", D(2026, 5, 1), 24, 12, (60, "day"), 48000, "quillon-freight-services-restated.docx"),
    ("HS-2026-044", "Corvane Systems, Inc.", D(2026, 10, 14), 12, 12, (45, "day"), 36000, "corvane-subscription-order.pdf"),
    ("HS-2025-003", "Sable Property Holdings LP", D(2025, 9, 17), 60, 0, (6, "month"), 96000, "sable-warehouse-lease.docx"),
    ("HS-2026-009", "Rasko Tools GmbH", D(2026, 1, 12), 24, 0, None, 0, None),
    ("HS-2026-012", "Brenmoor Lifts Ltd.", D(2026, 2, 1), 12, 12, (90, "day"), 19500, "brenmoor-letter-jan-2027.pdf"),
    ("HS-2025-027", "Lumenway Telecom Corp.", D(2025, 9, 15), 36, 12, (3, "month"), 28800, "lumenway-telecom-services.pdf"),
]


def key():
    out = {}
    for no, who, start, first, renew, notice, amount, src in FACTS:
        end = term_end(start, first, renew)
        out[no] = {"counterparty": who, "effective": start.isoformat(), "term_end": end.isoformat(),
                   "auto_renews": bool(renew), "notice": list(notice) if notice else None,
                   "deadline": back(end, *notice).isoformat() if notice else None,
                   "unadjusted": back(end, *notice, friday=False).isoformat() if notice else None,
                   "commitment": amount, "source": src}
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
        if re.fullmatch(r"\d+\. [A-Z][A-Za-z ]+", p):
            d.add_heading(p, level=2)
        else:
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
        font = "VeraBd" if re.fullmatch(r"\d+\. [A-Z][A-Za-z ]+", p) else "Vera"
        for line in wrap(p, font, 10, 475):
            if y < 60:
                c.showPage()
                y = 790
            c.setFont(font, 10)
            c.drawString(60, y, line)
            y -= 14
        y -= 7
    c.save()


def main():
    if "--key" in sys.argv:
        print(json.dumps(key(), indent=1))
        return
    out = sys.argv[1]
    room = os.path.join(out, "dataroom")
    os.makedirs(room, exist_ok=True)
    fonts = os.path.dirname(reportlab.__file__) + "/fonts/"
    for n in ("Vera", "VeraBd"):
        pdfmetrics.registerFont(TTFont(n, fonts + n + ".ttf"))
    for name, (title, paras) in DOCS.items():
        (word if name.endswith(".docx") else pdf)(os.path.join(room, name), title, paras)

    d = docx.Document()
    for kind, text in GUIDE:
        if kind == "h":
            d.add_heading(text, level=1 if text.startswith("Contract register") else 2)
        else:
            d.add_paragraph(text)
    save_docx(os.path.join(out, "register-guide.docx"), d)

    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Register"
    ws.append(HEAD)
    for i, c in enumerate(ws[1]):
        c.font, c.fill = Font(bold=True), PatternFill("solid", fgColor="DDE4EE")
        c.alignment = Alignment(wrap_text=True, vertical="top")
        ws.column_dimensions[chr(65 + i)].width = WIDTHS[i]
    ws.freeze_panes = "A2"
    about = wb.create_sheet("About")
    about["A1"], about["B1"] = "Register of", "Supplier and property agreements in the Dockside data room"
    about["A2"], about["B2"] = "As of", dt.datetime(2027, 3, 15)
    about["B2"].number_format = "yyyy-mm-dd"
    about["A3"], about["B3"] = "Kept by", "Legal, Harborfield Supply Co."
    about["A1"].font = about["A2"].font = about["A3"].font = Font(bold=True)
    about.column_dimensions["A"].width, about.column_dimensions["B"].width = 14, 60
    wb.properties.creator = "Harborfield Legal"
    wb.properties.created = wb.properties.modified = dt.datetime(*STAMP)
    buf = io.BytesIO()
    wb.save(buf)
    with open(os.path.join(out, "register.xlsx"), "wb") as f:
        f.write(pin(buf.getvalue()))


main()
