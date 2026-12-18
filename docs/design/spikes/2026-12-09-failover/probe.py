"""TCP-connect prober: exits 0 on first success, 1 after the cap.

argv: host port cap_seconds [t0_epoch]
"""

import socket
import sys
import time

host, port, cap = sys.argv[1], int(sys.argv[2]), float(sys.argv[3])
t0 = float(sys.argv[4]) if len(sys.argv) > 4 else time.time()

while True:
    if time.time() - t0 > cap:
        print(f"FAIL: no success within {cap:.0f}s")
        sys.exit(1)
    try:
        socket.create_connection((host, port), timeout=1).close()
        print(f"OK: traffic flows {time.time() - t0:.1f}s after the switch")
        sys.exit(0)
    except OSError:
        time.sleep(0.5)
