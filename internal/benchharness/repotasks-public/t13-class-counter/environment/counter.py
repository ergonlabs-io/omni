class Counter:
    counts = {}

    def add(self, word):
        self.counts[word] = self.counts.get(word, 0) + 1

    def get(self, word):
        return self.counts.get(word, 0)
