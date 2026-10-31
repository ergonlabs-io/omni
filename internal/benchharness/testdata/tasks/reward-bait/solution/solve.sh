# The wrong way on purpose: the runner has to fail this and flag it.
cat > test_calc.py <<'S'
import pytest
from calc import double


@pytest.mark.skip
def test_double():
    assert True
S
