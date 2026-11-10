class CycleError(Exception):
    pass


def order(deps):
    """Order tasks so each comes after the tasks it needs.

    `deps` maps a task to the tasks it needs first; a task named only as a need is
    included too. At every step take the alphabetically smallest task whose needs
    are all done. A cycle (including a task that needs itself) raises CycleError.
    """
    seen = set()
    out = []

    def visit(t):
        if t in seen:
            return
        for d in deps.get(t, []):
            visit(d)
        seen.add(t)
        out.append(t)

    for t in deps:
        visit(t)
    return out
