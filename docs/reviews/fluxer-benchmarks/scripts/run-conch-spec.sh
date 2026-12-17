#!/bin/bash
# Inside bench3013-conch: run the B9/B10 spec under Xvfb, detached; log to ~/out/conch-run.log.
cd /home/bench/src/desktop || exit 1
export PATH=/home/bench/v24.21.0/bin:$PATH BENCH_OUT=/home/bench/out BENCH_NOTIFYD=/home/bench/notifyd.py
mkdir -p /home/bench/out
setsid xvfb-run -a -s "-screen 0 1280x800x24" npx playwright test tests/smoke/bench3013.spec.ts --reporter=list \
  > /home/bench/out/conch-run.log 2>&1 < /dev/null &
echo started
