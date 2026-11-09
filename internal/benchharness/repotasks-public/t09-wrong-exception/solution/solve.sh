#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname account.py)"
cat > account.py <<'PY_EOF_0'
class InsufficientFunds(Exception):
    pass


class Account:
    def __init__(self, balance=0):
        self.balance = balance

    def withdraw(self, amount):
        if amount > self.balance:
            raise InsufficientFunds('insufficient funds')
        self.balance -= amount
        return self.balance
PY_EOF_0
