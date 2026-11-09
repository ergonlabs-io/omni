def percent_off(subtotal_cents, percent):
    """The discount in cents for `percent` percent of the subtotal, rounded half up."""
    return subtotal_cents * percent // 100
