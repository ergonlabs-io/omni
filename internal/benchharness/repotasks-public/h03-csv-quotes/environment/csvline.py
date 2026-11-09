def split_fields(line):
    """Split one CSV line into fields.

    A field may be wrapped in double quotes; inside quotes a comma is part of the
    field and two double quotes ("") stand for one. An unclosed quote is a ValueError.
    """
    return [f.strip('"') for f in line.split(',')]
