def compute_tax_summary(rows):
    return sum(r['tax'] for r in rows)
