# omni doc has no move for paragraphs, so the sections are rewritten in place.
f=/work/submission/word_006_section_reorder_seed.docx
view=$(omni doc read "$f")
hash=$(echo "$view" | head -1 | grep -o 'sha256:[0-9a-f]*')
anchor() { echo "$view" | grep -F -- "$1" | head -1 | cut -d' ' -f1; }
a_app=$(anchor '3. Appendix Materials'); a_appb=$(anchor 'Reference acronyms')
a_exe=$(anchor '1. Executive Summary'); a_exeb=$(anchor 'The refrigeration retrofit')
a_fin=$(anchor '2. Findings'); a_finb=$(anchor 'Vendor paperwork gaps')
omni doc edit "$f" --hash "$hash" --edits - <<JSON
[
 {"op":"replace","at":"$a_app","find":"3. Appendix Materials","with":"1. Executive Summary"},
 {"op":"replace","at":"$a_appb","find":"Reference acronyms, supplier abbreviations, and archived maintenance notes.","with":"The refrigeration retrofit is delayed by five days and needs one immediate go/no-go decision."},
 {"op":"replace","at":"$a_exe","find":"1. Executive Summary","with":"2. Findings"},
 {"op":"replace","at":"$a_exeb","find":"The refrigeration retrofit is delayed by five days and needs one immediate go/no-go decision.","with":"Vendor paperwork gaps and ownership confusion caused the current delay."},
 {"op":"replace","at":"$a_fin","find":"2. Findings","with":"3. Appendix Materials"},
 {"op":"replace","at":"$a_finb","find":"Vendor paperwork gaps and ownership confusion caused the current delay.","with":"Reference acronyms, supplier abbreviations, and archived maintenance notes."}
]
JSON
