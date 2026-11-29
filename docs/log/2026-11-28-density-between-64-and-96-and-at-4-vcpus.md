---
date: "2026-11-28"
order: 100
area: lab
title: density on metal between 64 and 96 busy vCPUs, and at 4 vCPUs a workspace (#634, labs 46203613322, 46203613298, this change)
issues: [634, 563]
runs: [46203613322, 46203613298]
---
#563 left open where between 64 and 96 busy workspaces a metal host's first login leaves the empty host's, and what workspaces of 4 vCPUs, the size its cost model prices, do. `density` as it stands, spin's shape and login, v20261127.03, c8i.metal-48xl (192 CPUs), `load=cpu`, 8 a row. *1 vCPU a workspace:* the first login read 316/339 empty, 328/386 beside 72 busy workspaces, 393/493 beside 80, 365/439 beside 88. *4 vCPUs a workspace:* 292/316 empty, 287/313 beside 12, 299/329 beside 16, 382/397 beside 24. *Read* by #563's line, a p95 within 25% of the empty row's in the same run (424 and 395 ms): 1 vCPU holds at 72 and not at 80 or 88; 4 vCPUs hold at 16 and not at 24, by 2 ms. Both runs cross at the same place in busy vCPUs, not workspaces: 64 and 72 busy hold, 80 and 96 do not, about 40-50% of the host's CPUs. At 8 a row a p95 is near the row's slowest boot, and 80 read slower than 88, so the line is past 72 busy vCPUs and before 80, not a point. *Status:* rows in docs/boot-time.md ("The bench fleet is nested, not metal"). The cost model's density input is #563's to take from them.
