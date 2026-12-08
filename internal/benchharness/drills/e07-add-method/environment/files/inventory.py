class Inventory:
    def __init__(self):
        self.items = {}

    def add(self, name, count):
        self.items[name] = self.items.get(name, 0) + count

    def count(self, name):
        return self.items.get(name, 0)


def empty():
    return Inventory()
