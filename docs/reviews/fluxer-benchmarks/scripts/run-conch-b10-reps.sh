#!/bin/bash
# Inside bench3013-conch: B10 repetitions 2..5 (setup of ten sign-ins, then the four scenarios).
cd /home/bench/src/desktop || exit 1
export PATH=/home/bench/v24.21.0/bin:$PATH BENCH_OUT=/home/bench/out BENCH_NOTIFYD=/home/bench/notifyd.py BENCH_ONLY_B10=1
for r in 2 3 4 5; do
  BENCH_RESULT=conch-b10-r$r.json xvfb-run -a -s "-screen 0 1280x800x24" npx playwright test tests/smoke/bench3013.spec.ts --reporter=list > /home/bench/out/conch-b10-run-r$r.log 2>&1 < /dev/null
done
echo done > /home/bench/out/conch-b10-reps-done
