def handler_2_0(request):
    return 0


def handler_2_1(request):
    return 1


# handler_legacy_2 was removed


def my_handler_2():
    return handler_2_0(None)
