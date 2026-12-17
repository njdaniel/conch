#!/bin/bash
# Inside bench3013-fluxer: repetitions 2..5 of the Fluxer B10 spec (run 1 already saved as r1).
cd /home/bench/src/desktop || exit 1
export PATH=/home/bench/v24.21.0/bin:$PATH
mv /home/bench/out/fluxer-b10.json /home/bench/out/fluxer-b10-r1.json 2>/dev/null
mv /home/bench/out/fluxer-run.log /home/bench/out/fluxer-run-r1.log 2>/dev/null
for r in 2 3 4 5; do
  xvfb-run -a -s "-screen 0 1280x800x24" npx playwright test tests/smoke/fxb10.spec.ts --reporter=list > /home/bench/out/fluxer-run-r$r.log 2>&1 < /dev/null
  mv /home/bench/out/fluxer-b10.json /home/bench/out/fluxer-b10-r$r.json
done
echo REPS-DONE > /home/bench/out/fluxer-reps-done
