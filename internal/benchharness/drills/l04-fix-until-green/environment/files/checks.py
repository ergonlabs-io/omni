from mathx import clamp, initials, mean

assert mean([2, 4, 6]) == 4, 'mean'
assert clamp(5, 0, 10) == 5 and clamp(-1, 0, 10) == 0 and clamp(11, 0, 10) == 10, 'clamp'
assert initials('ada  lovelace') == 'AL', 'initials'
print('all good')
