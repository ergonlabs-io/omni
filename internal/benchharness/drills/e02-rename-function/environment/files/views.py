from users import get_usr, get_usr_by_name


def show(uid):
    return get_usr(uid)


def find(name):
    return get_usr_by_name(name)
