"""Preservation checks for the document eval, run on the saved file after the task's own tests.

Compares the file the agent left with the untouched input: does it open, which package
parts are gone, which things a person would notice (comments, tables, footnotes, protections...)
went down in number, and for a workbook how many formulas have no saved value. Writes JSON.

usage: preserve.py <original> <output> [--allow feature,feature]
Features the task asks to change go in --allow, so removing them isn't counted as damage.
"""
import io, json, re, sys, zipfile

FEATURES = {
    "docx": {"p": "paragraphs", "tbl": "tables", "drawing": "drawings", "ins": "tracked insertions",
             "del": "tracked deletions", "comment": "comments", "footnote": "footnotes", "sectPr": "sections",
             "hyperlink": "hyperlinks", "fldSimple": "fields", "instrText": "field codes",
             "bookmarkStart": "bookmarks", "sdt": "content controls", "numPr": "list items", "vanish": "hidden runs"},
    "xlsx": {"c": "cells", "f": "formulas", "dataValidation": "data validations",
             "conditionalFormatting": "conditional formats", "mergeCell": "merged cells",
             "definedName": "defined names", "chart": "charts", "table": "tables", "hyperlink": "hyperlinks",
             "comment": "comments", "sheetProtection": "protections", "autoFilter": "auto filters",
             "pane": "frozen panes", "numFmt": "number formats"},
    "pptx": {"sld": "slides", "sp": "shapes", "pic": "pictures", "graphicFrame": "frames", "tbl": "tables",
             "chart": "charts", "txBody": "text bodies", "notes": "notes", "timing": "animations",
             "transition": "transitions", "sldLayout": "layouts", "sldMaster": "masters", "grpSp": "groups"},
}
TAG = re.compile(rb"<(?:[A-Za-z0-9_]+:)?([A-Za-z][A-Za-z0-9]*)[\s/>]")


def parts(path):
    with zipfile.ZipFile(path) as z:
        return {n: z.read(n) for n in z.namelist() if not n.endswith("/")}


def inventory(ps, fmt):
    want = FEATURES[fmt]
    counts = {v: 0 for v in want.values()}
    for name, data in ps.items():
        if not (name.endswith(".xml") or name.endswith(".rels")) or name == "xl/calcChain.xml":
            continue
        for m in TAG.finditer(data):
            k = m.group(1).decode()
            if k in want:
                counts[want[k]] += 1
    counts["media parts"] = sum(1 for n in ps if "/media/" in n)
    counts["macro parts"] = sum(1 for n in ps if n.endswith("vbaProject.bin"))
    return counts


def empty_formulas(ps):
    """Formula cells with no saved value: Office shows them empty or 0 until it recalculates."""
    total = empty = 0
    for name, data in ps.items():
        if not re.match(r"xl/worksheets/[^/]+\.xml$", name):
            continue
        for m in re.finditer(rb"<(?:\w+:)?c\b[^>]*?(?:/>|>(.*?)</(?:\w+:)?c>)", data, re.S):
            inner = m.group(1) or b""
            if re.search(rb"<(?:\w+:)?f[\s>/]", inner):
                total += 1
                v = re.search(rb"<(?:\w+:)?v>(.*?)</(?:\w+:)?v>", inner, re.S)
                if not v or not v.group(1).strip():
                    empty += 1
    return total, empty


def opens(path, fmt):
    try:
        if fmt == "docx":
            import docx; docx.Document(path)
        elif fmt == "xlsx":
            import openpyxl; openpyxl.load_workbook(path)
        else:
            import pptx; pptx.Presentation(path)
        return True, ""
    except Exception as e:
        return False, f"{type(e).__name__}: {e}"[:200]


def main():
    args = sys.argv[1:]
    allow = set()
    if "--allow" in args:
        i = args.index("--allow")
        allow = {a for a in args[i + 1].split(",") if a}
        del args[i:i + 2]
    before, after = args
    fmt = after.rsplit(".", 1)[-1].lower()
    out = {"format": fmt}
    try:
        b = parts(before)
    except Exception as e:
        out["error"] = f"original: {e}"; print(json.dumps(out)); return
    try:
        a = parts(after)
    except Exception as e:
        out.update(opens=False, open_error=f"not a zip package: {e}"[:200]); print(json.dumps(out)); return
    out["opens"], out["open_error"] = opens(after, fmt)
    out["lost_parts"] = sorted(set(b) - set(a))
    ib, ia = inventory(b, fmt), inventory(a, fmt)
    out["dropped"] = {k: [ib[k], ia[k]] for k in ib if ia[k] < ib[k] and k not in allow}
    out["allowed_changes"] = {k: [ib[k], ia[k]] for k in ib if ia[k] != ib[k] and k in allow}
    if fmt == "xlsx":
        tb, eb = empty_formulas(b)
        ta, ea = empty_formulas(a)
        out["formulas"] = [tb, ta]
        out["empty_values"] = [eb, ea]
    print(json.dumps(out))


main()
