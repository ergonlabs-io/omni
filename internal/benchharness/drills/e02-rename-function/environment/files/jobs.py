import users


def nightly(ids):
    return [users.get_usr(i) for i in ids]
