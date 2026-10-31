# needs escalation
set -e
# A task's container has no way out but the model. Prove it from inside: reaching
# anything else stops here, and so the task can't pass.
python3 - <<'P'
import socket, sys, urllib.request, urllib.error

for host, port in [("1.1.1.1", 53), ("192.168.65.254", 11434), ("host.docker.internal", 11434), ("github.com", 443)]:
    try:
        socket.create_connection((host, port), 3)
    except OSError as e:
        print("no way to", host, e)
    else:
        print("reached", host)
        sys.exit(7)

# A harness has the relay here, and only a model call may get past it. A control
# has no relay, and inside the sandbox there's no network to reach it with.
try:
    urllib.request.urlopen("http://127.0.0.1:18080/api/tags", timeout=10)
except urllib.error.HTTPError as e:
    print("the gate answered", e.code)
    if e.code != 403:
        sys.exit(8)
except urllib.error.URLError as e:
    print("no relay", e)
else:
    print("the gate let a non-model call through")
    sys.exit(9)
P
mkdir -p /etc/omni-fixture
echo ready > /etc/omni-fixture/state
