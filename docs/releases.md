<!-- Written by `spin-machine-dev releases doc` from docs/releases/*.json: edit those, never this. -->

# Releases, measured

The bench fleet measures each release once it is published (report.yml). It boots the release interleaved with the release before it, each by the spin-machine of its own commit, in the shape spin boots a workspace in. A release from before report.yml was measured by `spin-machine-dev releases measure`. Each record says the shape it booted, and a number is read only beside one in the same shape. The goal is 100 ms (docs/measuring.md). A Δ is read only between two releases booted in the same run, because the bench moves between runs by as much as a release does: v20261120.01's restore to first login was 158.9 ms p50 in one run and 167.0 in another (labs 44641240861, 44727451080). So a release's Δ is against the release measured with it, with its 95% interval. A Δ whose interval includes 0 is within noise, whatever its size. The chart draws each release's Δ against the release before it, around 0 and with its interval, cold and restore each on its own scale; its marks are not joined nor added up, as no run measured a level across runs. The levels are in the tables. `spin-machine-dev releases compare A B` puts two side by side.

![First SSH login, each release's Δ against the release before it in the same run](releases.svg)

## The goal, release by release

First SSH login, ms p50/p95. Δ is the p50 against the release before it, booted interleaved with it in the same run, and its [95% interval]: within noise when the interval includes 0.

| release | cold boot to first login | Δ | restore to first login | Δ | cold, QEMU started ahead | restore, QEMU started ahead |
|---|---|---|---|---|---|---|
| v20261119.02 | 518 / 536 |  | 181 / 183 |  | 476 / 485 | 154 / 162 |
| v20261120.01 | 508 / 516 | -3.2 [-10.1, +4.6] within noise | 185 / 305 | +2.1 [-2.9, +9.6] within noise | 482 / 491 | 156 / 172 |
| v20261120.02 | 502 / 513 | +1.2 [-4.0, +15.7] within noise | 182 / 632 | +1.1 [-2.0, +6.1] within noise | 472 / 484 | 155 / 162 |
| v20261120.03 | 474 / 485 | -35.7 [-43.1, -27.6] | 125 / 132 | -46.7 [-48.2, -43.5] | 446 / 459 | 102 / 106 |
| v20261120.04 | 456 / 477 | -14.3 [-20.4, -8.2] | 108 / 111 | -13.2 [-15.1, -11.4] | 428 / 440 | 83.2 / 87.1 |
| v20261121.01 | 464 / 486 | +1.1 [-1.7, +9.9] within noise | 110 / 116 | -2.2 [-4.7, +1.6] within noise | 442 / 461 | 83.7 / 90.8 |
| v20261122.01 | 464 / 485 | +5.0 [-0.2, +9.3] within noise | 110 / 115 | +2.5 [-0.8, +5.0] within noise | 432 / 449 | 83.6 / 88.4 |
| v20261122.02 | 411 / 425 | -57.4 [-65.4, -46.7] | 96.2 / 101 | -7.9 [-15.1, -4.0] | 383 / 395 | 80.1 / 92.7 |
| v20261122.03 | 410 / 429 | +2.3 [-3.7, +9.6] within noise | 90.2 / 98.6 | +4.5 [-7.1, +9.4] within noise | 381 / 388 | 82.4 / 91 |
| v20261122.04 | 418 / 438 | +6.8 [+0.1, +13.6] | 85.8 / 89.4 | -5.4 [-9.2, +0.1] within noise | 388 / 407 | 71.9 / 77.3 |
| v20261122.05 | 419 / 432 | +2.8 [-8.6, +9.9] within noise | 85.2 / 92.6 | +1.0 [-1.5, +4.2] within noise | 392 / 406 | 73.6 / 82.3 |
| v20261122.06 | 414 / 433 | -1.1 [-6.6, +11.9] within noise | 84.1 / 90 | -1.4 [-2.8, +3.6] within noise | 384 / 398 | 72.4 / 85.3 |
| v20261122.07 | 408 / 426 | -6.5 [-13.7, +4.3] within noise | 83.1 / 91.9 | -2.7 [-5.5, +1.1] within noise | 384 / 398 | 72.2 / 81 |
| v20261123.01 | 433 / 454 | -5.0 [-20.4, +6.8] within noise | 85.7 / 89.8 | -0.6 [-4.4, +3.4] within noise | 403 / 420 | 75.1 / 79.1 |
| v20261123.02 | 399 / 412 | -10.6 [-19.4, -0.5] | 83 / 86.3 | -0.1 [-2.4, +2.5] within noise | 372 / 386 | 72.9 / 78.6 |
| v20261123.03 | 393 / 410 | -23.5 [-30.5, -14.3] | 81 / 83.7 | -1.5 [-2.9, -0.1] | 366 / 381 | 70.3 / 76.7 |
| v20261123.04 | 398 / 409 | +2.1 [-1.9, +9.0] within noise | 81 / 83.5 | +0.8 [-0.9, +1.9] within noise | 369 / 385 | 69 / 71.8 |
| v20261123.05 | 378 / 405 | -5.7 [-15.5, +2.1] within noise | 79.4 / 83.1 | +0.7 [-0.4, +1.5] within noise | 345 / 368 | 69.2 / 71.2 |
| v20261123.06 | 370 / 388 | -9.6 [-16.9, -4.0] | 72.2 / 79.6 | -7.1 [-7.8, -5.6] | 349 / 362 | 69.1 / 71.5 |
| v20261123.07 | 370 / 379 | -3.5 [-12.9, +2.9] within noise | 69.7 / 71.6 | -3.8 [-4.8, -1.9] | 324 / 347 | 63.1 / 65.8 |
| v20261123.08 | 344 / 355 | -14.5 [-22.8, -6.8] | 70.8 / 73.2 | +0.3 [-0.3, +1.6] within noise | 324 / 332 | 63 / 66 |
| v20261124.01 | 376 / 386 | +0.0 [-5.6, +8.2] within noise | 74 / 79.5 | +1.1 [+0.1, +2.6] | 332 / 349 | 65.6 / 68.3 |
| v20261126.01 | 344 / 359 | +7.7 [+1.4, +16.7] | 70.2 / 74 | -0.4 [-1.0, +0.8] within noise | 324 / 338 | 63.7 / 65.8 |
| v20261126.02 | 359 / 379 | -0.3 [-4.8, +5.9] within noise | 70.6 / 73.9 | -0.6 [-1.9, +0.9] within noise | 332 / 347 | 63.5 / 65.2 |
| v20261126.03 | 359 / 372 | +12.1 [+2.6, +18.3] | 70.2 / 71.8 | +0.4 [-0.8, +1.5] within noise | 327 / 348 | 65.1 / 68 |
| v20261126.04 | 356 / 364 | +5.0 [-3.3, +9.8] within noise | 70.4 / 76.5 | -0.3 [-1.1, +0.8] within noise | 334 / 340 | 64.4 / 66.8 |
| v20261127.01 | 356 / 382 | -6.4 [-14.1, +6.3] within noise | 70.2 / 73.6 | +0.0 [-1.0, +1.2] within noise | 326 / 340 | 63.5 / 66.8 |
| v20261127.02 | 347 / 370 | -2.7 [-15.2, +6.4] within noise | 67.7 / 70.2 | -3.2 [-4.0, -2.4] | 325 / 335 | 63.8 / 67.1 |
| v20261127.03 | 349 / 357 | -3.0 [-8.6, +2.6] within noise | 67.6 / 70.1 | +0.4 [-0.8, +1.2] within noise | 327 / 346 | 63.1 / 65.7 |
| v20261130.01 | 905 / 922 | -11.5 [-21.3, -0.5] | 86.5 / 105 | +1.2 [-1.1, +2.9] within noise | 890 / 915 | 90.7 / 95.5 |
| v20261130.02 | 907 / 943 | -13.6 [-20.5, +2.3] within noise | 85.4 / 107 | +1.7 [-0.2, +5.9] within noise | 895 / 925 | 90.6 / 96.5 |
| v20261130.03 | 959 / 992 | +3.8 [-10.7, +23.6] within noise | 82.7 / 91 | -1.1 [-2.1, +0.8] within noise | 914 / 948 | 87.4 / 94.3 |
| v20261201.01 | 907 / 926 | -1.3 [-9.3, +10.6] within noise | 81 / 91.8 | -0.1 [-1.4, +3.9] within noise | 885 / 902 | 86.5 / 91.8 |
| v20261204.01 | 966 / 999 | -11.6 [-23.1, +2.7] within noise | 88.2 / 104 | -0.5 [-2.7, +2.5] within noise | 942 / 989 | 87.4 / 92 |
| v20261204.02 | 896 / 928 | +6.2 [-6.1, +21.1] within noise | 83.1 / 93.6 | +0.8 [-1.0, +3.0] within noise | 868 / 895 | 88.6 / 95.7 |
| v20261204.03 | 912 / 946 | -4.5 [-14.7, +14.8] within noise | 83.7 / 88.4 | -0.2 [-2.1, +2.5] within noise | 886 / 902 | 88.2 / 92.7 |
| v20261205.01 | 900 / 924 | +1.4 [-7.0, +12.7] within noise | 85.1 / 93.9 | +2.3 [-1.6, +4.0] within noise | 879 / 896 | 87.5 / 91.9 |
| v20261206.01 | 901 / 918 | +2.1 [-11.2, +7.2] within noise | 83.8 / 87.7 | +0.7 [-1.4, +2.4] within noise | 872 / 895 | 85.2 / 92 |
| v20261206.02 | 892 / 903 | -7.3 [-15.1, +5.2] within noise | 84.3 / 91.9 | -0.2 [-3.2, +4.1] within noise | 867 / 896 | 85.2 / 93.3 |
| v20261207.01 | 903 / 926 | -2.4 [-12.9, +10.1] within noise | 83.7 / 90.3 | +0.1 [-2.9, +2.6] within noise | 878 / 891 | 86.2 / 92.2 |
| v20261208.01 | 932 / 947 | +8.4 [-3.4, +20.5] within noise | 84.2 / 106 | -0.8 [-3.0, +3.0] within noise | 909 / 934 | 85.5 / 94.6 |
| v20261210.01 | 1188 / 1294 | +285.4 [+263.4, +307.7] | 78.7 / 95.6 | +0.1 [-1.2, +1.3] within noise | 1214 / 1355 | 86.9 / 95.1 |
| v20261210.02 | 1002 / 1131 | -0.2 [-80.5, +38.7] within noise | 82.5 / 97.9 | +0.7 [-2.0, +2.0] within noise | 968 / 1089 | 83.7 / 89.1 |
| v20261211.01 | 1028 / 1178 | +20.7 [-18.1, +59.7] within noise | 81.9 / 87.7 | +0.1 [-1.9, +3.5] within noise | 992 / 1108 | 86.6 / 94.9 |
| v20261211.02 | 1021 / 1204 | +14.8 [-24.1, +53.3] within noise | 80.9 / 102 | -0.4 [-3.6, +4.0] within noise | 984 / 1120 | 84.2 / 92.9 |
| v20261211.03 | 1003 / 1096 | -8.8 [-28.8, +53.2] within noise | 83.8 / 118 | -0.7 [-3.8, +2.5] within noise | 993 / 1086 | 84.5 / 91.9 |
| v20261213.01 | 1029 / 1113 | +22.3 [-10.1, +46.3] within noise | 83.7 / 93.7 | +0.6 [-0.1, +3.2] within noise | 999 / 1104 | 86.9 / 94.5 |
| v20261213.02 | 1004 / 1122 | +0.4 [-26.4, +51.4] within noise | 86 / 90 | +0.7 [-0.6, +3.0] within noise | 1019 / 1081 | 87.3 / 91.8 |
| v20261213.03 | 985 / 1089 | -18.7 [-46.3, +26.1] within noise | 84.8 / 106 | -0.1 [-2.3, +2.6] within noise | 982 / 1071 | 87.4 / 93.1 |
| v20261214.01 | 947 / 976 | -93.9 [-119.8, -72.4] | 81.9 / 95.1 | +0.3 [-1.5, +2.7] within noise | 923 / 942 | 85.8 / 92.2 |
| v20261214.03 | 859 / 870 | -2.4 [-10.6, +4.8] within noise | 82.6 / 92.8 | +1.2 [-0.7, +5.1] within noise | 798 / 813 | 83.2 / 89.6 |
| v20261216.01 | 862 / 885 |  | 78.6 / 82.7 |  | 807 / 821 | 81.3 / 85.4 |
| v20261216.02 | 758 / 777 | -5.8 [-15.8, +3.7] within noise | 80.3 / 106 | -0.8 [-2.1, +2.0] within noise | 795 / 822 | 81.6 / 87.4 |
| v20261217.01 | 762 / 779 | -1.9 [-6.7, +13.7] within noise | 82.2 / 107 | -1.2 [-2.7, +1.6] within noise | 808 / 825 | 83.6 / 86.7 |
| v20261217.02 | 769 / 789 | -7.3 [-14.2, +2.9] within noise | 82.9 / 114 | -0.9 [-3.6, +3.0] within noise | 802 / 829 | 83.5 / 88.3 |
| v20261218.01 | 768 / 788 |  | 82.7 / 93.8 | -0.2 [-2.6, +2.2] within noise | 830 / 852 | 84 / 87.9 |
| v20261218.02 | 703 / 717 | -41.1 [-47.1, -35.6] | 83.1 / 88 | +1.3 [-0.6, +4.2] within noise | 773 / 800 | 83.6 / 87.2 |
| v20261218.03 | 674 / 692 | -30.4 [-40.3, -21.0] | 82.4 / 95.2 | +0.3 [-1.4, +2.9] within noise | 765 / 782 | 83.3 / 87.6 |
| v20261218.04 | 610 / 618 | -69.3 [-77.3, -63.9] | 80.9 / 92.3 | -1.5 [-4.6, +1.5] within noise | 720 / 739 | 81.7 / 86.9 |
| v20261218.05 | 633 / 657 | -2.3 [-12.1, +19.1] within noise | 84 / 113 | +2.1 [-0.5, +4.6] within noise | 728 / 769 | 82 / 88.4 |
| v20261218.06 | 612 / 629 | -1.2 [-8.5, +5.1] within noise | 80.5 / 99.7 | -0.6 [-3.7, +3.1] within noise | 749 / 766 | 83.7 / 88.6 |
| v20261219.01 | 685 / 696 | -160.1 [-180.1, -135.5] | 147 / 155 |  | 716 / 729 | 91.1 / 114 |
| v20261221.01 | 692 / 706 | +2.9 [-6.3, +8.7] within noise | 150 / 178 | -1.0 [-6.9, +4.2] within noise | 728 / 749 | 93.2 / 103 |
| v20261222.01 | 696 / 715 | -2.6 [-13.3, +4.8] within noise | 147 / 176 | -3.0 [-7.1, +2.5] within noise | 738 / 754 | 91.4 / 100 |
| v20261223.01 | 729 / 743 | +5.3 [+1.6, +13.1] | 153 / 188 | +3.8 [+0.2, +7.8] | 767 / 795 | 91.3 / 96.9 |
| v20261224.01 | 700 / 714 | +2.4 [-7.2, +11.2] within noise | 151 / 200 | +0.6 [-3.2, +7.4] within noise | 736 / 756 | 90.8 / 100 |
| v20261224.02 | 713 / 737 | -1.5 [-17.9, +7.9] within noise | 151 / 173 | +2.8 [-1.5, +10.1] within noise | 736 / 752 | 92.8 / 103 |
| v20261225.01 | 700 / 709 | -1.3 [-8.9, +8.4] within noise | 151 / 192 | +2.6 [-4.0, +5.3] within noise | 746 / 755 | 91.5 / 103 |
| v20261225.02 | 719 / 733 | -5.9 [-14.5, +3.5] within noise | 156 / 190 | -1.3 [-9.9, +9.8] within noise | 767 / 796 | 95.2 / 114 |
| v20261226.01 | 676 / 700 | -6.3 [-13.9, +3.4] within noise | 148 / 188 | -0.8 [-19.9, +19.6] within noise | 731 / 742 | 93 / 115 |
| v20261227.01 | 675 / 694 | -8.9 [-19.0, -0.8] | 159 / 224 | +9.5 [-20.2, +23.9] within noise | 735 / 753 | 94.8 / 122 |
| v20261230.01 | 676 / 691 | -5.7 [-13.4, +1.9] within noise | 149 / 186 | -3.2 [-15.1, +15.3] within noise | 730 / 758 | 95.3 / 112 |
| v20270101.01 | 690 / 704 | +9.4 [+3.9, +12.0] | 155 / 200 | +7.5 [-5.7, +14.0] within noise | 739 / 752 | 95.5 / 122 |
| v20270101.02 | 690 / 704 | +2.7 [-4.5, +7.5] within noise | 154 / 194 | +3.1 [-3.6, +8.8] within noise | 748 / 821 | 97.9 / 120 |

v20270101.02 against the goal: cold +590 ms, restore +54 ms.

## Diagnostics

Not targets: what moves behind the goal's numbers (docs/measuring.md, "The goal"). p50.

| release | save ms | state MiB | kernel to "Freeing" ms | QEMU RSS MiB |
|---|---|---|---|---|
| v20261119.02 | 180 | 183 | 90.2 | 240 |
| v20261120.01 | 181 | 183 | 88.8 | 240 |
| v20261120.02 | 176 | 182 | 89.3 | 238 |
| v20261120.03 | 122 | 178 | 70.8 | 234 |
| v20261120.04 | 122 | 178 | 79.9 | 232 |
| v20261121.01 | 125 | 179 | 82.6 | 232 |
| v20261122.01 | 122 | 179 | 82.2 | 232 |
| v20261122.02 | 138 | 179 | 83.2 | 230 |
| v20261122.03 | 139 | 179 | 82.4 | 230 |
| v20261122.04 | 139 | 179 | 81.9 | 228 |
| v20261122.05 | 139 | 179 | 83.7 | 228 |
| v20261122.06 | 138 | 179 | 81.9 | 228 |
| v20261122.07 | 139 | 179 | 82.8 | 228 |
| v20261123.01 | 140 | 179 | 86.8 | 228 |
| v20261123.02 | 138 | 178 | 83 | 228 |
| v20261123.03 | 133 | 183 | 86.2 | 226 |
| v20261123.04 | 133 | 183 | 86.1 | 226 |
| v20261123.05 | 135 | 185 | 76 | 224 |
| v20261123.06 | 126 | 185 | 76.3 | 226 |
| v20261123.07 | 114 | 153 | 78.3 | 212 |
| v20261123.08 | 115 | 153 | 68.9 | 210 |
| v20261124.01 | 121 | 153 | 70.4 | 210 |
| v20261126.01 | 114 | 156 | 68.9 | 215 |
| v20261126.02 | 118 | 157 | 69.4 | 215 |
| v20261126.03 | 115 | 159 | 80.3 | 217 |
| v20261126.04 | 113 | 159 | 80.3 | 217 |
| v20261127.01 | 119 | 159 | 84.2 | 217 |
| v20261127.02 | 114 | 159 | 77.1 | 224 |
| v20261127.03 | 117 | 159 | 80.2 | 224 |
| v20261130.01 | 170 | 281 | 175 | 351 |
| v20261130.02 | 171 | 282 | 175 | 351 |
| v20261130.03 | 169 | 258 | 184 | 320 |
| v20261201.01 | 160 | 259 | 171 | 319 |
| v20261204.01 | 169 | 258 | 191 | 319 |
| v20261204.02 | 162 | 258 | 172 | 319 |
| v20261204.03 | 163 | 258 | 178 | 320 |
| v20261205.01 | 163 | 257 | 180 | 319 |
| v20261206.01 | 162 | 258 | 174 | 319 |
| v20261206.02 | 160 | 258 | 172 | 319 |
| v20261207.01 | 162 | 258 | 175 | 319 |
| v20261208.01 | 167 | 257 | 180 | 319 |
| v20261210.01 | 164 | 259 | 191 | 433 |
| v20261210.02 | 159 | 257 | 192 | 319 |
| v20261211.01 | 162 | 257 | 177 | 319 |
| v20261211.02 | 168 | 257 | 176 | 319 |
| v20261211.03 | 159 | 258 | 175 | 319 |
| v20261213.01 | 164 | 264 | 179 | 319 |
| v20261213.02 | 167 | 257 | 181 | 319 |
| v20261213.03 | 160 | 257 | 171 | 319 |
| v20261214.01 | 169 | 257 | 184 | 320 |
| v20261214.03 | 158 | 251 | 166 | 311 |
| v20261216.01 | 158 | 251 | 168 | 311 |
| v20261216.02 | 159 | 251 | 168 | 306 |
| v20261217.01 | 159 | 251 | 168 | 314 |
| v20261217.02 | 158 | 251 | 168 | 316 |
| v20261218.01 | 164 | 251 | 174 | 324 |
| v20261218.02 | 158 | 250 | 169 | 314 |
| v20261218.03 | 155 | 251 | 167 | 324 |
| v20261218.04 | 154 | 245 | 165 | 310 |
| v20261218.05 | 160 | 245 | 164 | 314 |
| v20261218.06 | 163 | 245 | 166 | 310 |
| v20261219.01 | 150 | 234 | 165 | 323 |
| v20261221.01 | 156 | 234 | 164 | 324 |
| v20261222.01 | 154 | 235 | 166 | 325 |
| v20261223.01 | 160 | 235 | 172 | 325 |
| v20261224.01 | 152 | 235 | 163 | 324 |
| v20261224.02 | 155 | 235 | 166 | 325 |
| v20261225.01 | 157 | 235 | 169 | 325 |
| v20261225.02 | 159 | 236 | 172 | 325 |
| v20261226.01 | 152 | 237 | 162 | 326 |
| v20261227.01 | 152 | 236 | 163 | 326 |
| v20261230.01 | 152 | 237 | 163 | 326 |
| v20270101.01 | 155 | 236 | 165 | 326 |
| v20270101.02 | 154 | 237 | 166 | 326 |

## Bounds

Never candidates, measured with each release so that they stay bounds (docs/measuring.md). The no-systemd floor: the release's first SSH login by the lane, ms p50/p95, and the same release with no systemd before sshd, booted interleaved in the same run. Δ is the second's p50 less the first's and its [95% interval], read as a release's Δ is: the gap bounds what systemd costs.

| release | first login by the lane | no systemd before sshd | Δ |
|---|---|---|---|
| v20261119.02 | - | - |  |
| v20261120.01 | - | - |  |
| v20261120.02 | - | - |  |
| v20261120.03 | - | - |  |
| v20261120.04 | - | - |  |
| v20261121.01 | - | - |  |
| v20261122.01 | - | - |  |
| v20261122.02 | - | - |  |
| v20261122.03 | 399 / 414 | 232 / 239 | -166.7 [-171.9, -159.3] |
| v20261122.04 | 435 / 451 | 232 / 239 | -202.4 [-207.3, -198.6] |
| v20261122.05 | 442 / 460 | 237 / 246 | -205.4 [-212.9, -196.2] |
| v20261122.06 | 434 / 444 | 230 / 235 | -204.2 [-208.5, -200.3] |
| v20261122.07 | 436 / 459 | 232 / 240 | -203.8 [-210.1, -193.3] |
| v20261123.01 | 449 / 468 | 246 / 260 | -203.8 [-210.8, -196.5] |
| v20261123.02 | 413 / 426 | 229 / 236 | -184.3 [-189.2, -178.0] |
| v20261123.03 | 395 / 408 | 236 / 242 | -158.5 [-162.6, -152.0] |
| v20261123.04 | 393 / 404 | 235 / 242 | -158.6 [-163.3, -155.3] |
| v20261123.05 | 376 / 392 | 224 / 233 | -152.5 [-155.9, -148.5] |
| v20261123.06 | 369 / 382 | 218 / 227 | -151.0 [-155.1, -147.4] |
| v20261123.07 | 357 / 368 | 202 / 212 | -154.5 [-160.5, -147.9] |
| v20261123.08 | 344 / 354 | 186 / 194 | -158.1 [-162.6, -151.5] |
| v20261124.01 | 345 / 358 | 194 / 202 | -150.7 [-161.9, -146.9] |
| v20261126.01 | 345 / 351 | 189 / 193 | -155.8 [-159.3, -152.4] |
| v20261126.02 | 353 / 361 | 194 / 198 | -159.0 [-162.5, -155.3] |
| v20261126.03 | 354 / 365 | 184 / 197 | -169.2 [-172.9, -161.0] |
| v20261126.04 | 354 / 373 | 186 / 194 | -168.0 [-175.6, -164.4] |
| v20261127.01 | 364 / 374 | 194 / 199 | -170.7 [-174.1, -164.7] |
| v20261127.02 | 344 / 359 | 179 / 184 | -165.0 [-169.9, -162.2] |
| v20261127.03 | 352 / 360 | 186 / 191 | -166.5 [-170.4, -162.9] |
| v20261130.01 | 914 / 935 | 742 / 758 | -173.0 [-182.5, -166.0] |
| v20261130.02 | 919 / 942 | 757 / 772 | -161.8 [-166.9, -155.4] |
| v20261130.03 | 958 / 996 | 785 / 845 | -172.5 [-193.3, -151.3] |
| v20261201.01 | 906 / 935 | 743 / 760 | -163.8 [-173.0, -157.3] |
| v20261204.01 | 981 / 1013 | 801 / 817 | -179.6 [-190.0, -172.7] |
| v20261204.02 | 900 / 918 | 729 / 746 | -170.6 [-177.9, -160.5] |
| v20261204.03 | 920 / 946 | 754 / 772 | -165.6 [-180.8, -155.6] |
| v20261205.01 | 937 / 961 | 769 / 788 | -168.6 [-176.0, -159.2] |
| v20261206.01 | 907 / 923 | 739 / 749 | -168.0 [-178.3, -160.7] |
| v20261206.02 | 894 / 909 | 734 / 747 | -160.2 [-170.8, -154.9] |
| v20261207.01 | 901 / 921 | 732 / 747 | -169.4 [-178.7, -158.1] |
| v20261208.01 | 930 / 958 | 765 / 778 | -164.6 [-178.0, -159.8] |
| v20261210.01 | 1208 / 1315 | 1053 / 1138 | -154.8 [-225.8, -121.5] |
| v20261210.02 | 1078 / 1144 | 875 / 932 | -203.3 [-223.9, -143.3] |
| v20261211.01 | 989 / 1084 | 860 / 983 | -128.7 [-182.2, -100.0] |
| v20261211.02 | 992 / 1142 | 826 / 938 | -165.4 [-203.0, -138.2] |
| v20261211.03 | 996 / 1052 | 839 / 930 | -156.4 [-186.8, -114.5] |
| v20261213.01 | 1052 / 1148 | 853 / 917 | -199.1 [-233.2, -141.3] |
| v20261213.02 | 1060 / 1218 | 861 / 949 | -199.1 [-242.6, -165.8] |
| v20261213.03 | 1008 / 1135 | 828 / 937 | -180.0 [-208.2, -132.0] |
| v20261214.01 | 952 / 977 | 779 / 794 | -172.1 [-187.3, -165.4] |
| v20261214.03 | 866 / 881 | 699 / 712 | -167.1 [-174.2, -161.5] |
| v20261216.01 | 865 / 893 | 700 / 708 | -164.7 [-171.4, -158.3] |
| v20261216.02 | 864 / 886 | 697 / 710 | -166.9 [-173.4, -162.1] |
| v20261217.01 | 876 / 901 | 704 / 712 | -171.9 [-180.4, -164.3] |
| v20261217.02 | 875 / 896 | 701 / 715 | -173.5 [-179.9, -163.9] |
| v20261218.01 | 896 / 911 | 731 / 739 | -165.8 [-179.7, -160.4] |
| v20261218.02 | 845 / 861 | 672 / 693 | -172.6 [-180.0, -162.2] |
| v20261218.03 | 835 / 850 | 670 / 687 | -165.8 [-169.8, -160.4] |
| v20261218.04 | 793 / 804 | 623 / 633 | -170.6 [-174.0, -163.3] |
| v20261218.05 | 789 / 798 | 618 / 635 | -171.6 [-177.1, -162.5] |
| v20261218.06 | 796 / 814 | 625 / 643 | -170.4 [-173.3, -154.7] |
| v20261219.01 | 789 / 802 | 624 / 635 | -165.7 [-174.6, -158.7] |
| v20261221.01 | 792 / 806 | 624 / 634 | -168.1 [-172.3, -160.7] |
| v20261222.01 | 797 / 814 | 623 / 638 | -174.1 [-179.1, -163.2] |
| v20261223.01 | 829 / 838 | 653 / 662 | -175.8 [-179.8, -170.4] |
| v20261224.01 | 786 / 802 | 617 / 629 | -169.1 [-173.2, -158.9] |
| v20261224.02 | 793 / 807 | 622 / 636 | -171.1 [-176.1, -164.9] |
| v20261225.01 | 801 / 830 | 633 / 657 | -168.0 [-183.0, -160.2] |
| v20261225.02 | 818 / 835 | 652 / 664 | -165.6 [-178.3, -161.8] |
| v20261226.01 | 789 / 810 | 620 / 634 | -168.9 [-176.0, -164.4] |
| v20261227.01 | 786 / 797 | 616 / 634 | -169.7 [-172.5, -162.9] |
| v20261230.01 | 789 / 802 | 625 / 644 | -164.6 [-169.6, -160.0] |
| v20270101.01 | 801 / 823 | 635 / 647 | -166.3 [-173.0, -158.3] |
| v20270101.02 | 801 / 858 | 634 / 675 | -167.1 [-180.1, -153.9] |

## Where each was measured

| release | measured | host | shape | boots of each probe | against | run | bootchart | kernel | units | ledger | chain | order |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| [v20261119.02](releases/v20261119.02.json) | 2026-11-20 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 4 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261119.01 | [44820465606](https://github.com/spin-stack/spin-machine/actions/runs/44820465606) |  |  |  |  |  |  |
| [v20261120.01](releases/v20261120.01.json) | 2026-11-20 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 4 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261119.02 | [44820465606](https://github.com/spin-stack/spin-machine/actions/runs/44820465606) |  |  |  |  |  |  |
| [v20261120.02](releases/v20261120.02.json) | 2026-11-20 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 4 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261120.01 | [44820465606](https://github.com/spin-stack/spin-machine/actions/runs/44820465606) |  |  |  |  |  |  |
| [v20261120.03](releases/v20261120.03.json) | 2026-11-20 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 4 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261120.02 | [44809542263](https://github.com/spin-stack/spin-machine/actions/runs/44809542263) |  |  |  |  |  |  |
| [v20261120.04](releases/v20261120.04.json) | 2026-11-20 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 4 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261120.03 | [44811347183](https://github.com/spin-stack/spin-machine/actions/runs/44811347183) |  |  |  |  |  |  |
| [v20261121.01](releases/v20261121.01.json) | 2026-11-21 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261120.04 | [44911249078](https://github.com/spin-stack/machine/actions/runs/44911249078) |  |  |  |  |  |  |
| [v20261122.01](releases/v20261122.01.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261121.01 | [44973276221](https://github.com/spin-stack/machine/actions/runs/44973276221) |  |  |  |  |  |  |
| [v20261122.02](releases/v20261122.02.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.01 | [44990321803](https://github.com/spin-stack/machine/actions/runs/44990321803) |  |  |  |  |  |  |
| [v20261122.03](releases/v20261122.03.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.02 | [45029297865](https://github.com/spin-stack/machine/actions/runs/45029297865) |  |  |  |  |  |  |
| [v20261122.04](releases/v20261122.04.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.03 | [45041820698](https://github.com/spin-stack/machine/actions/runs/45041820698) | [processes](releases/v20261122.04-bootchart.svg) |  | [units](releases/v20261122.04-plot.svg) |  |  |  |
| [v20261122.05](releases/v20261122.05.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.04 | [45057290275](https://github.com/spin-stack/machine/actions/runs/45057290275) | [processes](releases/v20261122.05-bootchart.svg) |  | [units](releases/v20261122.05-plot.svg) |  |  |  |
| [v20261122.06](releases/v20261122.06.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.05 | [45067270005](https://github.com/spin-stack/machine/actions/runs/45067270005) | [processes](releases/v20261122.06-bootchart.svg) |  | [units](releases/v20261122.06-plot.svg) |  |  |  |
| [v20261122.07](releases/v20261122.07.json) | 2026-11-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.06 | [45077375325](https://github.com/spin-stack/machine/actions/runs/45077375325) | [processes](releases/v20261122.07-bootchart.svg) |  | [units](releases/v20261122.07-plot.svg) | [ledger](releases/v20261122.07-ledger.txt) |  |  |
| [v20261123.01](releases/v20261123.01.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261122.07 | [45085900639](https://github.com/spin-stack/machine/actions/runs/45085900639) | [processes](releases/v20261123.01-bootchart.svg) |  | [units](releases/v20261123.01-plot.svg) | [ledger](releases/v20261123.01-ledger.txt) |  |  |
| [v20261123.02](releases/v20261123.02.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.01 | [45095165628](https://github.com/spin-stack/machine/actions/runs/45095165628) | [processes](releases/v20261123.02-bootchart.svg) |  | [units](releases/v20261123.02-plot.svg) | [ledger](releases/v20261123.02-ledger.txt) |  |  |
| [v20261123.03](releases/v20261123.03.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.02 | [45105007693](https://github.com/spin-stack/machine/actions/runs/45105007693) | [processes](releases/v20261123.03-bootchart.svg) |  | [units](releases/v20261123.03-plot.svg) | [ledger](releases/v20261123.03-ledger.txt) |  |  |
| [v20261123.04](releases/v20261123.04.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.03 | [45106918113](https://github.com/spin-stack/machine/actions/runs/45106918113) | [processes](releases/v20261123.04-bootchart.svg) |  | [units](releases/v20261123.04-plot.svg) | [ledger](releases/v20261123.04-ledger.txt) |  |  |
| [v20261123.05](releases/v20261123.05.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.04 | [45162223476](https://github.com/spin-stack/machine/actions/runs/45162223476) | [processes](releases/v20261123.05-bootchart.svg) |  | [units](releases/v20261123.05-plot.svg) | [ledger](releases/v20261123.05-ledger.txt) | [chain](releases/v20261123.05-chain.txt) | [order](releases/v20261123.05-order.svg) |
| [v20261123.06](releases/v20261123.06.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.05 | [45186363949](https://github.com/spin-stack/machine/actions/runs/45186363949) | [processes](releases/v20261123.06-bootchart.svg) |  | [units](releases/v20261123.06-plot.svg) | [ledger](releases/v20261123.06-ledger.txt) | [chain](releases/v20261123.06-chain.txt) | [order](releases/v20261123.06-order.svg) |
| [v20261123.07](releases/v20261123.07.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.06 | [45241645340](https://github.com/spin-stack/machine/actions/runs/45241645340) | [processes](releases/v20261123.07-bootchart.svg) |  | [units](releases/v20261123.07-plot.svg) | [ledger](releases/v20261123.07-ledger.txt) | [chain](releases/v20261123.07-chain.txt) | [order](releases/v20261123.07-order.svg) |
| [v20261123.08](releases/v20261123.08.json) | 2026-11-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.07 | [45272720291](https://github.com/spin-stack/machine/actions/runs/45272720291) | [processes](releases/v20261123.08-bootchart.svg) |  | [units](releases/v20261123.08-plot.svg) | [ledger](releases/v20261123.08-ledger.txt) | [chain](releases/v20261123.08-chain.txt) | [order](releases/v20261123.08-order.svg) |
| [v20261124.01](releases/v20261124.01.json) | 2026-11-24 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261123.08 | [45302141723](https://github.com/spin-stack/machine/actions/runs/45302141723) | [processes](releases/v20261124.01-bootchart.svg) |  | [units](releases/v20261124.01-plot.svg) | [ledger](releases/v20261124.01-ledger.txt) | [chain](releases/v20261124.01-chain.txt) | [order](releases/v20261124.01-order.svg) |
| [v20261126.01](releases/v20261126.01.json) | 2026-11-26 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261124.01 | [45819169536](https://github.com/spin-stack/machine/actions/runs/45819169536) | [processes](releases/v20261126.01-bootchart.svg) |  | [units](releases/v20261126.01-plot.svg) | [ledger](releases/v20261126.01-ledger.txt) | [chain](releases/v20261126.01-chain.txt) | [order](releases/v20261126.01-order.svg) |
| [v20261126.02](releases/v20261126.02.json) | 2026-11-26 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261126.01 | [45856619196](https://github.com/spin-stack/machine/actions/runs/45856619196) | [processes](releases/v20261126.02-bootchart.svg) |  | [units](releases/v20261126.02-plot.svg) | [ledger](releases/v20261126.02-ledger.txt) | [chain](releases/v20261126.02-chain.txt) | [order](releases/v20261126.02-order.svg) |
| [v20261126.03](releases/v20261126.03.json) | 2026-11-26 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261126.02 | [45896255778](https://github.com/spin-stack/machine/actions/runs/45896255778) | [processes](releases/v20261126.03-bootchart.svg) |  | [units](releases/v20261126.03-plot.svg) | [ledger](releases/v20261126.03-ledger.txt) | [chain](releases/v20261126.03-chain.txt) | [order](releases/v20261126.03-order.svg) |
| [v20261126.04](releases/v20261126.04.json) | 2026-11-26 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261126.03 | [45907031308](https://github.com/spin-stack/machine/actions/runs/45907031308) | [processes](releases/v20261126.04-bootchart.svg) |  | [units](releases/v20261126.04-plot.svg) | [ledger](releases/v20261126.04-ledger.txt) | [chain](releases/v20261126.04-chain.txt) | [order](releases/v20261126.04-order.svg) |
| [v20261127.01](releases/v20261127.01.json) | 2026-11-27 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261126.04 | [46027708488](https://github.com/spin-stack/machine/actions/runs/46027708488) | [processes](releases/v20261127.01-bootchart.svg) |  | [units](releases/v20261127.01-plot.svg) | [ledger](releases/v20261127.01-ledger.txt) | [chain](releases/v20261127.01-chain.txt) | [order](releases/v20261127.01-order.svg) |
| [v20261127.02](releases/v20261127.02.json) | 2026-11-27 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261127.01 | [46053071877](https://github.com/spin-stack/machine/actions/runs/46053071877) | [processes](releases/v20261127.02-bootchart.svg) |  | [units](releases/v20261127.02-plot.svg) |  | [chain](releases/v20261127.02-chain.txt) | [order](releases/v20261127.02-order.svg) |
| [v20261127.03](releases/v20261127.03.json) | 2026-11-27 | c8id.4xlarge, nested | 1 of 16 vCPUs, 128 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login | 20 | v20261127.02 | [46080473302](https://github.com/spin-stack/machine/actions/runs/46080473302) | [processes](releases/v20261127.03-bootchart.svg) |  | [units](releases/v20261127.03-plot.svg) | [ledger](releases/v20261127.03-ledger.txt) | [chain](releases/v20261127.03-chain.txt) | [order](releases/v20261127.03-order.svg) |
| [v20261130.01](releases/v20261130.01.json) | 2026-11-30 | c8id.4xlarge, nested | 1 of 16 vCPUs, 512 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login, a TPM and shirudo | 20 | v20261129.01 | [46407838315](https://github.com/spin-stack/machine/actions/runs/46407838315) | [processes](releases/v20261130.01-bootchart.svg) |  | [units](releases/v20261130.01-plot.svg) | [ledger](releases/v20261130.01-ledger.txt) | [chain](releases/v20261130.01-chain.txt) | [order](releases/v20261130.01-order.svg) |
| [v20261130.02](releases/v20261130.02.json) | 2026-11-30 | c8id.4xlarge, nested | 1 of 16 vCPUs, 512 of 8192 MiB, 16 hotplug disks, sized to 2048 MiB, spin's login, a TPM and shirudo | 20 | v20261130.01 | [46465672158](https://github.com/spin-stack/machine/actions/runs/46465672158) | [processes](releases/v20261130.02-bootchart.svg) |  | [units](releases/v20261130.02-plot.svg) | [ledger](releases/v20261130.02-ledger.txt) | [chain](releases/v20261130.02-chain.txt) | [order](releases/v20261130.02-order.svg) |
| [v20261130.03](releases/v20261130.03.json) | 2026-11-30 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261130.02 | [46532280160](https://github.com/spin-stack/machine/actions/runs/46532280160) | [processes](releases/v20261130.03-bootchart.svg) |  | [units](releases/v20261130.03-plot.svg) | [ledger](releases/v20261130.03-ledger.txt) | [chain](releases/v20261130.03-chain.txt) | [order](releases/v20261130.03-order.svg) |
| [v20261201.01](releases/v20261201.01.json) | 2026-12-01 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261130.03 | [46556725519](https://github.com/spin-stack/machine/actions/runs/46556725519) | [processes](releases/v20261201.01-bootchart.svg) |  | [units](releases/v20261201.01-plot.svg) | [ledger](releases/v20261201.01-ledger.txt) | [chain](releases/v20261201.01-chain.txt) | [order](releases/v20261201.01-order.svg) |
| [v20261204.01](releases/v20261204.01.json) | 2026-12-04 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261201.01 | [47238297996](https://github.com/spin-stack/machine/actions/runs/47238297996) | [processes](releases/v20261204.01-bootchart.svg) |  | [units](releases/v20261204.01-plot.svg) | [ledger](releases/v20261204.01-ledger.txt) | [chain](releases/v20261204.01-chain.txt) | [order](releases/v20261204.01-order.svg) |
| [v20261204.02](releases/v20261204.02.json) | 2026-12-04 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261204.01 | [47367870158](https://github.com/spin-stack/machine/actions/runs/47367870158) | [processes](releases/v20261204.02-bootchart.svg) |  | [units](releases/v20261204.02-plot.svg) | [ledger](releases/v20261204.02-ledger.txt) | [chain](releases/v20261204.02-chain.txt) | [order](releases/v20261204.02-order.svg) |
| [v20261204.03](releases/v20261204.03.json) | 2026-12-04 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261204.02 | [47427838768](https://github.com/spin-stack/machine/actions/runs/47427838768) | [processes](releases/v20261204.03-bootchart.svg) |  | [units](releases/v20261204.03-plot.svg) | [ledger](releases/v20261204.03-ledger.txt) | [chain](releases/v20261204.03-chain.txt) | [order](releases/v20261204.03-order.svg) |
| [v20261205.01](releases/v20261205.01.json) | 2026-12-05 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261204.03 | [47541649690](https://github.com/spin-stack/machine/actions/runs/47541649690) | [processes](releases/v20261205.01-bootchart.svg) |  | [units](releases/v20261205.01-plot.svg) | [ledger](releases/v20261205.01-ledger.txt) | [chain](releases/v20261205.01-chain.txt) | [order](releases/v20261205.01-order.svg) |
| [v20261206.01](releases/v20261206.01.json) | 2026-12-06 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261205.01 | [47652201627](https://github.com/spin-stack/machine/actions/runs/47652201627) | [processes](releases/v20261206.01-bootchart.svg) |  | [units](releases/v20261206.01-plot.svg) | [ledger](releases/v20261206.01-ledger.txt) | [chain](releases/v20261206.01-chain.txt) | [order](releases/v20261206.01-order.svg) |
| [v20261206.02](releases/v20261206.02.json) | 2026-12-06 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261206.01 | [47691618880](https://github.com/spin-stack/machine/actions/runs/47691618880) | [processes](releases/v20261206.02-bootchart.svg) |  | [units](releases/v20261206.02-plot.svg) | [ledger](releases/v20261206.02-ledger.txt) | [chain](releases/v20261206.02-chain.txt) | [order](releases/v20261206.02-order.svg) |
| [v20261207.01](releases/v20261207.01.json) | 2026-12-07 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261206.02 | [47726429447](https://github.com/spin-stack/machine/actions/runs/47726429447) | [processes](releases/v20261207.01-bootchart.svg) |  | [units](releases/v20261207.01-plot.svg) | [ledger](releases/v20261207.01-ledger.txt) | [chain](releases/v20261207.01-chain.txt) | [order](releases/v20261207.01-order.svg) |
| [v20261208.01](releases/v20261208.01.json) | 2026-12-08 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261207.01 | [47960311955](https://github.com/spin-stack/machine/actions/runs/47960311955) | [processes](releases/v20261208.01-bootchart.svg) |  | [units](releases/v20261208.01-plot.svg) | [ledger](releases/v20261208.01-ledger.txt) | [chain](releases/v20261208.01-chain.txt) | [order](releases/v20261208.01-order.svg) |
| [v20261210.01](releases/v20261210.01.json) | 2026-12-10 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261208.01 | [48528491687](https://github.com/spin-stack/machine/actions/runs/48528491687) | [processes](releases/v20261210.01-bootchart.svg) |  | [units](releases/v20261210.01-plot.svg) |  | [chain](releases/v20261210.01-chain.txt) | [order](releases/v20261210.01-order.svg) |
| [v20261210.02](releases/v20261210.02.json) | 2026-12-10 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261210.01 | [48580403093](https://github.com/spin-stack/machine/actions/runs/48580403093) | [processes](releases/v20261210.02-bootchart.svg) |  | [units](releases/v20261210.02-plot.svg) | [ledger](releases/v20261210.02-ledger.txt) | [chain](releases/v20261210.02-chain.txt) | [order](releases/v20261210.02-order.svg) |
| [v20261211.01](releases/v20261211.01.json) | 2026-12-11 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261210.02 | [48688154368](https://github.com/spin-stack/machine/actions/runs/48688154368) | [processes](releases/v20261211.01-bootchart.svg) |  | [units](releases/v20261211.01-plot.svg) | [ledger](releases/v20261211.01-ledger.txt) | [chain](releases/v20261211.01-chain.txt) | [order](releases/v20261211.01-order.svg) |
| [v20261211.02](releases/v20261211.02.json) | 2026-12-11 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261211.01 | [48773116126](https://github.com/spin-stack/machine/actions/runs/48773116126) | [processes](releases/v20261211.02-bootchart.svg) |  | [units](releases/v20261211.02-plot.svg) | [ledger](releases/v20261211.02-ledger.txt) | [chain](releases/v20261211.02-chain.txt) | [order](releases/v20261211.02-order.svg) |
| [v20261211.03](releases/v20261211.03.json) | 2026-12-11 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261211.02 | [48796834121](https://github.com/spin-stack/machine/actions/runs/48796834121) | [processes](releases/v20261211.03-bootchart.svg) |  | [units](releases/v20261211.03-plot.svg) | [ledger](releases/v20261211.03-ledger.txt) | [chain](releases/v20261211.03-chain.txt) | [order](releases/v20261211.03-order.svg) |
| [v20261213.01](releases/v20261213.01.json) | 2026-12-13 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261211.03 | [49072667178](https://github.com/spin-stack/machine/actions/runs/49072667178) | [processes](releases/v20261213.01-bootchart.svg) |  | [units](releases/v20261213.01-plot.svg) | [ledger](releases/v20261213.01-ledger.txt) | [chain](releases/v20261213.01-chain.txt) | [order](releases/v20261213.01-order.svg) |
| [v20261213.02](releases/v20261213.02.json) | 2026-12-13 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261213.01 | [49144917044](https://github.com/spin-stack/machine/actions/runs/49144917044) | [processes](releases/v20261213.02-bootchart.svg) |  | [units](releases/v20261213.02-plot.svg) | [ledger](releases/v20261213.02-ledger.txt) | [chain](releases/v20261213.02-chain.txt) | [order](releases/v20261213.02-order.svg) |
| [v20261213.03](releases/v20261213.03.json) | 2026-12-13 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261213.02 | [49170663379](https://github.com/spin-stack/machine/actions/runs/49170663379) | [processes](releases/v20261213.03-bootchart.svg) |  | [units](releases/v20261213.03-plot.svg) | [ledger](releases/v20261213.03-ledger.txt) | [chain](releases/v20261213.03-chain.txt) | [order](releases/v20261213.03-order.svg) |
| [v20261214.01](releases/v20261214.01.json) | 2026-12-14 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261213.03 | [49194820609](https://github.com/spin-stack/machine/actions/runs/49194820609) | [processes](releases/v20261214.01-bootchart.svg) |  | [units](releases/v20261214.01-plot.svg) | [ledger](releases/v20261214.01-ledger.txt) | [chain](releases/v20261214.01-chain.txt) | [order](releases/v20261214.01-order.svg) |
| [v20261214.03](releases/v20261214.03.json) | 2026-12-14 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261214.02 | [49402713899](https://github.com/spin-stack/machine/actions/runs/49402713899) | [processes](releases/v20261214.03-bootchart.svg) |  | [units](releases/v20261214.03-plot.svg) | [ledger](releases/v20261214.03-ledger.txt) | [chain](releases/v20261214.03-chain.txt) | [order](releases/v20261214.03-order.svg) |
| [v20261216.01](releases/v20261216.01.json) | 2026-12-16 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, a TPM and shirudo | 20 | v20261214.03 | [49800845762](https://github.com/spin-stack/machine/actions/runs/49800845762) | [processes](releases/v20261216.01-bootchart.svg) | [kernel](releases/v20261216.01-kernel-bootchart.svg) | [units](releases/v20261216.01-plot.svg) | [ledger](releases/v20261216.01-ledger.txt) | [chain](releases/v20261216.01-chain.txt) | [order](releases/v20261216.01-order.svg) |
| [v20261216.02](releases/v20261216.02.json) | 2026-12-16 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261216.01 | [49855203839](https://github.com/spin-stack/machine/actions/runs/49855203839) | [processes](releases/v20261216.02-bootchart.svg) | [kernel](releases/v20261216.02-kernel-bootchart.svg) | [units](releases/v20261216.02-plot.svg) | [ledger](releases/v20261216.02-ledger.txt) | [chain](releases/v20261216.02-chain.txt) | [order](releases/v20261216.02-order.svg) |
| [v20261217.01](releases/v20261217.01.json) | 2026-12-17 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261216.02 | [49961663121](https://github.com/spin-stack/machine/actions/runs/49961663121) | [processes](releases/v20261217.01-bootchart.svg) | [kernel](releases/v20261217.01-kernel-bootchart.svg) | [units](releases/v20261217.01-plot.svg) | [ledger](releases/v20261217.01-ledger.txt) | [chain](releases/v20261217.01-chain.txt) | [order](releases/v20261217.01-order.svg) |
| [v20261217.02](releases/v20261217.02.json) | 2026-12-17 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261217.01 | [50152940428](https://github.com/spin-stack/machine/actions/runs/50152940428) | [processes](releases/v20261217.02-bootchart.svg) | [kernel](releases/v20261217.02-kernel-bootchart.svg) | [units](releases/v20261217.02-plot.svg) | [ledger](releases/v20261217.02-ledger.txt) | [chain](releases/v20261217.02-chain.txt) | [order](releases/v20261217.02-order.svg) |
| [v20261218.01](releases/v20261218.01.json) | 2026-12-18 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261217.02 | [50205145279](https://github.com/spin-stack/machine/actions/runs/50205145279) | [processes](releases/v20261218.01-bootchart.svg) | [kernel](releases/v20261218.01-kernel-bootchart.svg) | [units](releases/v20261218.01-plot.svg) | [ledger](releases/v20261218.01-ledger.txt) | [chain](releases/v20261218.01-chain.txt) | [order](releases/v20261218.01-order.svg) |
| [v20261218.02](releases/v20261218.02.json) | 2026-12-18 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261218.01 | [50262145848](https://github.com/spin-stack/machine/actions/runs/50262145848) | [processes](releases/v20261218.02-bootchart.svg) | [kernel](releases/v20261218.02-kernel-bootchart.svg) | [units](releases/v20261218.02-plot.svg) | [ledger](releases/v20261218.02-ledger.txt) | [chain](releases/v20261218.02-chain.txt) | [order](releases/v20261218.02-order.svg) |
| [v20261218.03](releases/v20261218.03.json) | 2026-12-18 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261218.02 | [50277605315](https://github.com/spin-stack/machine/actions/runs/50277605315) | [processes](releases/v20261218.03-bootchart.svg) | [kernel](releases/v20261218.03-kernel-bootchart.svg) | [units](releases/v20261218.03-plot.svg) | [ledger](releases/v20261218.03-ledger.txt) | [chain](releases/v20261218.03-chain.txt) | [order](releases/v20261218.03-order.svg) |
| [v20261218.04](releases/v20261218.04.json) | 2026-12-18 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261218.03 | [50304415072](https://github.com/spin-stack/machine/actions/runs/50304415072) | [processes](releases/v20261218.04-bootchart.svg) | [kernel](releases/v20261218.04-kernel-bootchart.svg) | [units](releases/v20261218.04-plot.svg) | [ledger](releases/v20261218.04-ledger.txt) | [chain](releases/v20261218.04-chain.txt) | [order](releases/v20261218.04-order.svg) |
| [v20261218.05](releases/v20261218.05.json) | 2026-12-18 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261218.04 | [50352545628](https://github.com/spin-stack/machine/actions/runs/50352545628) | [processes](releases/v20261218.05-bootchart.svg) | [kernel](releases/v20261218.05-kernel-bootchart.svg) | [units](releases/v20261218.05-plot.svg) | [ledger](releases/v20261218.05-ledger.txt) | [chain](releases/v20261218.05-chain.txt) | [order](releases/v20261218.05-order.svg) |
| [v20261218.06](releases/v20261218.06.json) | 2026-12-18 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine | 20 | v20261218.05 | [50367468103](https://github.com/spin-stack/machine/actions/runs/50367468103) | [processes](releases/v20261218.06-bootchart.svg) | [kernel](releases/v20261218.06-kernel-bootchart.svg) | [units](releases/v20261218.06-plot.svg) | [ledger](releases/v20261218.06-ledger.txt) | [chain](releases/v20261218.06-chain.txt) | [order](releases/v20261218.06-order.svg) |
| [v20261219.01](releases/v20261219.01.json) | 2026-12-20 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261218.06 | [50554718030](https://github.com/spin-stack/machine/actions/runs/50554718030) | [processes](releases/v20261219.01-bootchart.svg) | [kernel](releases/v20261219.01-kernel-bootchart.svg) | [units](releases/v20261219.01-plot.svg) | [ledger](releases/v20261219.01-ledger.txt) | [chain](releases/v20261219.01-chain.txt) | [order](releases/v20261219.01-order.svg) |
| [v20261221.01](releases/v20261221.01.json) | 2026-12-21 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261219.01 | [50709426023](https://github.com/spin-stack/machine/actions/runs/50709426023) | [processes](releases/v20261221.01-bootchart.svg) | [kernel](releases/v20261221.01-kernel-bootchart.svg) | [units](releases/v20261221.01-plot.svg) | [ledger](releases/v20261221.01-ledger.txt) | [chain](releases/v20261221.01-chain.txt) | [order](releases/v20261221.01-order.svg) |
| [v20261222.01](releases/v20261222.01.json) | 2026-12-22 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261221.01 | [51064137659](https://github.com/spin-stack/machine/actions/runs/51064137659) | [processes](releases/v20261222.01-bootchart.svg) | [kernel](releases/v20261222.01-kernel-bootchart.svg) | [units](releases/v20261222.01-plot.svg) | [ledger](releases/v20261222.01-ledger.txt) | [chain](releases/v20261222.01-chain.txt) | [order](releases/v20261222.01-order.svg) |
| [v20261223.01](releases/v20261223.01.json) | 2026-12-23 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261222.01 | [51412169517](https://github.com/spin-stack/machine/actions/runs/51412169517) | [processes](releases/v20261223.01-bootchart.svg) | [kernel](releases/v20261223.01-kernel-bootchart.svg) | [units](releases/v20261223.01-plot.svg) | [ledger](releases/v20261223.01-ledger.txt) | [chain](releases/v20261223.01-chain.txt) | [order](releases/v20261223.01-order.svg) |
| [v20261224.01](releases/v20261224.01.json) | 2026-12-24 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261223.01 | [51550102552](https://github.com/spin-stack/machine/actions/runs/51550102552) | [processes](releases/v20261224.01-bootchart.svg) | [kernel](releases/v20261224.01-kernel-bootchart.svg) | [units](releases/v20261224.01-plot.svg) | [ledger](releases/v20261224.01-ledger.txt) | [chain](releases/v20261224.01-chain.txt) | [order](releases/v20261224.01-order.svg) |
| [v20261224.02](releases/v20261224.02.json) | 2026-12-24 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261224.01 | [51670198239](https://github.com/spin-stack/machine/actions/runs/51670198239) | [processes](releases/v20261224.02-bootchart.svg) | [kernel](releases/v20261224.02-kernel-bootchart.svg) | [units](releases/v20261224.02-plot.svg) | [ledger](releases/v20261224.02-ledger.txt) | [chain](releases/v20261224.02-chain.txt) | [order](releases/v20261224.02-order.svg) |
| [v20261225.01](releases/v20261225.01.json) | 2026-12-25 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261224.02 | [51720107458](https://github.com/spin-stack/machine/actions/runs/51720107458) | [processes](releases/v20261225.01-bootchart.svg) | [kernel](releases/v20261225.01-kernel-bootchart.svg) | [units](releases/v20261225.01-plot.svg) |  | [chain](releases/v20261225.01-chain.txt) | [order](releases/v20261225.01-order.svg) |
| [v20261225.02](releases/v20261225.02.json) | 2026-12-25 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261225.01 | [51860242792](https://github.com/spin-stack/machine/actions/runs/51860242792) | [processes](releases/v20261225.02-bootchart.svg) | [kernel](releases/v20261225.02-kernel-bootchart.svg) | [units](releases/v20261225.02-plot.svg) |  | [chain](releases/v20261225.02-chain.txt) | [order](releases/v20261225.02-order.svg) |
| [v20261226.01](releases/v20261226.01.json) | 2026-12-26 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261225.02 | [51972729299](https://github.com/spin-stack/machine/actions/runs/51972729299) | [processes](releases/v20261226.01-bootchart.svg) | [kernel](releases/v20261226.01-kernel-bootchart.svg) | [units](releases/v20261226.01-plot.svg) |  | [chain](releases/v20261226.01-chain.txt) | [order](releases/v20261226.01-order.svg) |
| [v20261227.01](releases/v20261227.01.json) | 2026-12-27 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261226.01 | [52159695630](https://github.com/spin-stack/machine/actions/runs/52159695630) | [processes](releases/v20261227.01-bootchart.svg) | [kernel](releases/v20261227.01-kernel-bootchart.svg) | [units](releases/v20261227.01-plot.svg) |  | [chain](releases/v20261227.01-chain.txt) | [order](releases/v20261227.01-order.svg) |
| [v20261230.01](releases/v20261230.01.json) | 2026-12-30 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261227.01 | [52803241256](https://github.com/spin-stack/machine/actions/runs/52803241256) | [processes](releases/v20261230.01-bootchart.svg) | [kernel](releases/v20261230.01-kernel-bootchart.svg) | [units](releases/v20261230.01-plot.svg) |  | [chain](releases/v20261230.01-chain.txt) | [order](releases/v20261230.01-order.svg) |
| [v20270101.01](releases/v20270101.01.json) | 2027-01-01 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20261230.01 | [53136971970](https://github.com/spin-stack/machine/actions/runs/53136971970) | [processes](releases/v20270101.01-bootchart.svg) | [kernel](releases/v20270101.01-kernel-bootchart.svg) | [units](releases/v20270101.01-plot.svg) |  | [chain](releases/v20270101.01-chain.txt) | [order](releases/v20270101.01-order.svg) |
| [v20270101.02](releases/v20270101.02.json) | 2027-01-01 | c8id.4xlarge, nested | 1 of 16 vCPUs, 2048 of 8192 MiB, 16 hotplug disks, spin's login, spin's machine, a NIC on a TAP | 20 | v20270101.01 | [53211142223](https://github.com/spin-stack/machine/actions/runs/53211142223) | [processes](releases/v20270101.02-bootchart.svg) | [kernel](releases/v20270101.02-kernel-bootchart.svg) | [units](releases/v20270101.02-plot.svg) |  | [chain](releases/v20270101.02-chain.txt) | [order](releases/v20270101.02-order.svg) |
