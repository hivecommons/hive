# Dashboard stillness harness

Measures whether the dashboard moves without the reader touching it
(hivecommons/hive#27640). It loads the real `static/index.html` against a
replay of recorded API answers in Playwright WebKit and Chromium, at a desktop
and a phone viewport, scrolls into a section, and records after every painted
frame:

- `window.scrollY`;
- the viewport position of the section under the centre of the screen, and of
  the element under it;
- the scroll position inside the section (sections are fixed-size boxes that
  scroll inside, `static-src/js/section-size.js`);
- every section height change, and every programmatic scroll with its stack.

Any change that is not within 400 ms of the harness's own input is counted.
Long timers (polls, the version check, watchdogs) run 10 times faster, so a
few seconds stand for a minute.

It is not part of CI: it needs browsers and a recording of a live hive, which
holds that hive's data. The causes it found are covered by
`src/pkg/dashboard/dashboard_stays_put.test.js`, which CI does run.

## Scenarios

Each run takes one section at one depth through, in turn:

| phase | what happens |
|---|---|
| `idle` | recorded data rotates as on a live hive |
| `churn` | every list shrinks to half, empties and grows between polls |
| `error` | every API call answers 500, then recovers |
| `empty` | every API call answers `{}`, then recovers |
| `down-up` | the server drops every connection, then comes back |
| `hidden-visible` | the tab is hidden, then shown |
| `toast` | three toasts |
| `resize` | the window gets narrower and shorter, then back |
| `reload` | the tab reloads |
| `reload-slow` | the tab reloads and every API answer is 2.5 s late |
| `version` | the hive reports a new build and the page reloads itself |
| `restart` | the hive restarts: down, up but `initializing`, a reload in the middle, a tenth of the data with `restartRefresh` set, then all of it |

For the first eight, `maxScrollStep`, `maxSecStep` and `inner` are the largest
single-frame moves of the window, of the section box and of the scroll inside
it, and `drift` is how far the reader's spot (in the Activity Monitor: their
row) is from where it was once the fault has cleared. For the reload phases,
`drift` is the same, `jumps` counts the changes of `scrollY` while the
sections were drawn, and `topFrames` the frames drawn at the top of the page
although the reader was far down it.

## Running it

```sh
cd hack/dashboard-stillness
npm install --no-save playwright && npx playwright install webkit chromium

# 1. Record a hive you may read (GET only; the token stays in a shell variable).
#    The recording holds that hive's data: keep it out of the repository.
./record.sh https://your-hive.example /tmp/hive-rec

# 2. One section, one browser:
node server.mjs --port=8901 --index=../../src/pkg/dashboard/static/index.html --rec=/tmp/hive-rec &
node still.mjs --engine=webkit --vp=desktop --section=pr-throughput-section --depth=0.6 --url=http://127.0.0.1:8901/

# 3. A matrix. HARNESS_CONCURRENCY browsers at a time (default 2); every
#    server and browser it starts is killed when a job ends or the run is
#    interrupted.
node run.mjs --tag=after --index=$PWD/../../src/pkg/dashboard/static/index.html --rec=/tmp/hive-rec \
  --engines=webkit,chromium --vps=desktop,phone --sections=pr-throughput-section,activity-monitor-section --depths=0.2,0.7
node summary.mjs runs/after

# 4. Memory: one Chromium tab left open with sped-up timers; the heap is
#    collected before each sample.
node soak.mjs --url=http://127.0.0.1:8901/ --mins=8
```

To compare with an older build, pass that build's `index.html` as `--index`.
