from .intervals import merge


def free_slots(busy, day_start, day_end, min_len=1):
    """Free [start, end) slots within the day that are at least min_len long."""
    slots = []
    cur = day_start
    for s, e in merge(busy):
        s, e = max(s, day_start), min(e, day_end)
        if s >= e:
            continue
        if s - cur >= min_len:
            slots.append((cur, s))
        cur = max(cur, e)
    if day_end - cur >= min_len:
        slots.append((cur, day_end))
    return slots
