// The cover is a print assembled from layers of color, each cut with a repeatable rough edge.
const get = (id) => document.getElementById(id)
const many = (n, fn) => Array.from({ length: n }, (_, i) => fn(i)).join('')
const rng = (seed) => () => (seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0) / 4294967296
const rand = rng(84430)
const path = (fill, d) => '<path fill="' + fill + '" d="' + d + '"/>'
function crags(color, coordinates, base = 860, noise = 5) {
  const [start, end] = [coordinates[0], coordinates.at(-1)]
  const points = coordinates.map(([x, y], i) => {
    if (!i) return 'M' + x + ' ' + y
    const [x0, y0] = coordinates[i - 1]
    const n = Math.ceil(Math.hypot(x - x0, y - y0) / 6)
    return many(
      n,
      (j) =>
        'L' +
        Math.round(x0 + ((j + 1) * (x - x0)) / n + (rand() - 0.5) * noise) +
        ' ' +
        Math.round(y0 + ((j + 1) * (y - y0)) / n + (rand() - 0.5) * noise),
    )
  })
  return path(color, points.join('') + 'L' + end[0] + ' ' + base + 'H' + start[0] + 'Z')
}
function ellipse(x, y, rx, ry, fill, a = 1) {
  return (
    '<ellipse cx="' + x + '" cy="' + y + '" rx="' + rx + '" ry="' + ry + '" fill="' + fill + '" opacity="' + a + '"/>'
  )
}
function pine(x, y, h, c) {
  const pts = [
    [0, 0],
    [-0.045, 0.23],
    [-0.025, 0.22],
    [-0.09, 0.5],
    [-0.055, 0.45],
    [-0.12, 0.75],
    [-0.085, 0.68],
    [-0.155, 0.94],
    [-0.015, 0.87],
    [-0.01, 1],
    [0.01, 1],
    [0.02, 0.86],
    [0.17, 0.94],
    [0.09, 0.7],
    [0.12, 0.75],
    [0.056, 0.45],
    [0.091, 0.5],
    [0.028, 0.21],
    [0.05, 0.24],
  ]
  return path(c, 'M' + pts.map(([dx, dy]) => Math.round(x + dx * h) + ',' + Math.round(y - h + dy * h)).join('L') + 'Z')
}
function sail(x, y, k) {
  return (
    '<g transform="translate(' +
    x +
    ' ' +
    y +
    ') scale(' +
    k +
    ')">' +
    path('#ffefbc', 'M-15-7 4-50V-7zM7-38 21-7H7z') +
    path('#103a43', 'M-18-5H24L19 0H-13z') +
    path('#fff1b4', 'M-21 4h39l-19 2zM-4 9h15l-4 1z') +
    '</g>'
  )
}
const sky =
  '<defs><linearGradient id="sky" x1="0" x2="0" y2="1"><stop stop-color="#eaa256"/><stop offset=".54" stop-color="#ffe096"/></linearGradient>' +
  '<linearGradient id="sea" x1="0" x2="0" y2="1"><stop stop-color="#bed8ba"/><stop offset=".45" stop-color="#5da89c"/><stop offset="1" stop-color="#207878"/></linearGradient>' +
  '<filter id="paper"><feTurbulence type="fractalNoise" baseFrequency=".67" numOctaves="3" stitchTiles="stitch"/></filter></defs>' +
  '<rect width="1500" height="850" fill="url(#sky)"/>' +
  ellipse(1015, 227, 164, 164, '#fff2bc') +
  many(18, () => ellipse(500 + rand() * 950, rand() * 311, rand() * 183, 0.5 + rand() * 3, '#ffefbb', 0.4)) +
  '<path d="M872 113q12-3 23 7 7-10 15-11M860 163q8-5 16-2 1-6 9-9M815 124q7 1 11 6 4-4 11-5M1298 143q8-9 17-6 3-8 13-12" fill="none" stroke="#30504e" stroke-width="3"/>'

// Afternoon light on the granite face of Half Dome.
const dome =
  path(
    '#b45336',
    'M954 405L1032 334 1055 318 1073 214 1090 205 1092 172Q1101 162 1121 163C1180 161 1216 226 1241 266L1282 303 1356 391 1350 502H953Z',
  ) +
  path(
    '#e88842',
    'M1030 344 1055 318 1073 214 1090 205 1092 172Q1101 162 1121 163Q1160 163 1193 203L1192 213 1174 190 1172 219 1157 188 1159 259 1138 325 1143 269 1112 327 1086 354 1094 291 1083 297 1080 256 1065 322Z',
  ) +
  path(
    '#ffbe64',
    'M1066 300 1076 216 1093 213 1095 175 1104 169 1091 242 1088 219 1082 236 1072 294ZM1120 163Q1154 161 1182 197L1143 173 1142 215 1134 178 1114 169Z',
  ) +
  path('#994333', 'M1092 342L1153 300 1166 247 1164 280 1179 317 1197 299 1154 393 1164 426 973 417Z') +
  path(
    '#733a39',
    'M1159 179Q1192 183 1249 268L1355 361 1386 444 1141 411 1183 351 1226 313 1201 307 1200 284 1217 305 1203 256 1174 217 1194 233 1174 199Z',
  ) +
  many(30, () => {
    const x = 1090 + rand() * 55,
      y = 178 + rand() * 124
    return (
      '<path d="M' +
      x +
      ' ' +
      y +
      'l-3 17 -2 -1 -5 ' +
      (5 + rand() * 22) +
      '" fill="none" stroke="#82352a" stroke-width=".85" opacity=".34"/>'
    )
  })
const mountains =
  crags('#cf7e47', [
    [315, 301],
    [516, 326],
    [696, 290],
    [783, 352],
    [853, 319],
    [884, 352],
    [913, 343],
    [949, 352],
    [1005, 335],
    [1107, 364],
    [1273, 283],
    [1300, 301],
    [1510, 207],
  ]) +
  crags('#b96739', [
    [330, 310],
    [689, 262],
    [796, 313],
    [853, 333],
    [905, 390],
    [1039, 337],
    [1080, 396],
    [1311, 315],
    [1410, 284],
    [1510, 285],
  ]) +
  dome +
  crags('#834736', [
    [626, 383],
    [764, 320],
    [856, 392],
    [914, 427],
    [983, 396],
    [1022, 409],
    [1046, 386],
    [1103, 368],
    [1172, 303],
    [1228, 365],
    [1308, 337],
    [1510, 258],
  ]) +
  crags('#4a5450', [
    [545, 309],
    [816, 377],
    [952, 453],
    [1012, 420],
    [1076, 389],
    [1147, 423],
    [1233, 367],
    [1357, 366],
    [1510, 283],
  ]) +
  path('#77493b', 'M1400 280L1430 237 1486 223 1510 214 1510 422 1271 478 1389 382Z') +
  path('#a75c40', 'M1400 280l30-43 56-14-44 26-28 101-7-41-18 73z') +
  path('#ffe0a5', 'M1401 279l-3 25-9 23-4 40-18 71-21 34 38-33 11-74-2-31 12-32 2-25z') +
  path('#ffe1b1', 'M1385 369l-12 46 7-12-2 27-12 30 16-3z') +
  crags('#195455', [
    [610, 290],
    [786, 367],
    [919, 455],
    [998, 489],
    [1067, 448],
    [1138, 457],
    [1214, 399],
    [1249, 413],
    [1275, 396],
    [1378, 470],
    [1477, 334],
    [1510, 296],
  ]) +
  many(175, () => {
    const x = 1000 + rand() * 510,
      y = 543 - (x - 1000) * 0.21 + 23 * Math.sin(x / 35)
    return pine(x, y, 27 + rand() * 36, '#144950')
  }) +
  crags('#144950', [
    [741, 531],
    [878, 473],
    [974, 550],
    [1120, 513],
    [1185, 498],
    [1268, 452],
    [1342, 482],
    [1431, 399],
    [1510, 331],
  ])
const valley =
  path('#dfa24b', 'M600 513H1500V850H600Z') +
  many(480, (i) =>
    ellipse(
      595 + rand() * 915,
      513 + rand() * 320,
      3 + rand() * 30,
      1 + rand() * 2,
      i % 3 ? '#b45424' : '#ffcf68',
      i % 3 ? 0.19 : 0.52,
    ),
  ) +
  path('#074047', 'M635 529L899 524Q1094 539 1150 551L744 564Z') +
  path('#0c4349', 'M906 539L912 517Q1011 514 1084 525L1062 543Z') +
  path('#185658', 'M1388 523 1122 535 1239 555 1082 568 1422 611 1510 621 1510 463Z') +
  many(99, () => {
    const x = 1196 + rand() * 316
    return pine(x, 570 + (x - 1212) * 0.14, 15 + rand() * (x - 1055) * 0.38, '#0c4349')
  }) +
  path(
    '#6b482e',
    'M1066 516Q1303 533 997 565T1176 647Q1356 673 1010 755L1176 800Q1482 673 1204 626T1128 561T1066 516Z',
  ) +
  path(
    'url(#sea)',
    'M1066 516Q1303 531 997 561T1176 644Q1356 669 1010 752L1176 800Q1482 670 1204 622T1128 557T1066 516Z',
  ) +
  path(
    '#ffe7a4',
    'M1167 530C1171 535 1143 540 1110 543L1019 563 905 583Q905 564 1034 555ZM1036 564Q939 579 992 590L1056 598 953 592 946 579ZM1161 627Q1277 641 1291 661L1263 646 1245 647Z',
  ) +
  many(112, (i) =>
    ellipse(934 + rand() * 286, 560 + rand() * 33, rand() * 11, 0.85, i % 3 ? '#ffdf99' : '#295a52', 0.55),
  ) +
  crags('#0a3b42', [
    [1287, 746],
    [1340, 674],
    [1376, 655],
    [1481, 617],
    [1512, 557],
  ]) +
  many(52, () => {
    const x = 1310 + rand() * 200
    return pine(x, 775 - (x - 1300) * 0.8, 60 + rand() * (x - 1290) * 2, '#0a3b42')
  })
function hiker(x, y, k, jacket) {
  return (
    '<g transform="translate(' +
    x +
    ' ' +
    y +
    ') scale(' +
    k +
    ')">' +
    path('#092731', 'M-10-44H9L13 0H7L0-29-7 0H-14Z') +
    path('#cb5531', 'M-12 0h6l5-1v4h-13zm19 0h6l3-2v5H7z') +
    path(jacket, 'M-12-40Q-13-69-6-70L-7-78H6L9-68 13-65 19-44H9V-39Z') +
    path('#501f25', 'M-8-73Q-12-87-1-86L6-84 8-75 2-79 0-71Z') +
    path('#ed8141', 'M-9-80Q-5-92 5-85L8-80H14V-79H-9Z') +
    path('#132f35', 'M-16-63l3-5 15 1 4 5v20h-22Z') +
    path('#2c5552', 'M-13-59H2v12h-15z') +
    path('#542823', 'M-19-62h25v5h-25z') +
    '</g>'
  )
}
const near =
  crags(
    '#18535a',
    [
      [-8, -11],
      [370, -29],
      [580, 143],
      [629, 200],
      [684, 214],
      [803, 390],
      [856, 449],
      [974, 520],
    ],
    536,
  ) +
  crags(
    '#0e4247',
    [
      [-8, -11],
      [459, -30],
      [570, 173],
      [661, 249],
      [699, 347],
      [741, 380],
      [763, 468],
      [863, 553],
    ],
    573,
  ) +
  crags('#0a373a', [
    [-8, -24],
    [377, -30],
    [456, 65],
    [487, 115],
    [577, 217],
    [620, 309],
    [698, 403],
    [741, 528],
    [849, 622],
    [1001, 681],
    [1105, 763],
    [1212, 861],
  ]) +
  many(40, () => {
    const x = 626 + rand() * 230
    return pine(x, 458 + (x - 620) * 0.91, 36 + rand() * 145, '#0a373a')
  }) +
  path('#0a373a', 'M-1-8h339L601 223 667 640H-1Z') +
  pine(693, 802, 561, '#0a3436') +
  pine(765, 823, 490, '#0a3436') +
  crags('#0c262e', [
    [650, 724],
    [846, 698],
    [941, 702],
    [972, 682],
    [1010, 687],
    [1035, 716],
    [1021, 759],
    [1102, 809],
    [1134, 858],
  ]) +
  path('#863c2a', 'M844 698l97 4 31-20 37 5-28 11-82 14Z') +
  path('#462f31', 'M1009 687l26 29-16 37-1-38-22-7z') +
  hiker(928, 700, 0.86, '#ffdd84') +
  hiker(974, 683, 1.01, '#ff7345') +
  crags('#091f27', [
    [-4, 689],
    [338, 643],
    [702, 692],
    [942, 785],
    [1098, 745],
    [1190, 729],
    [1294, 696],
    [1380, 798],
    [1510, 745],
  ]) +
  many(39, () => {
    const x = 1194 + rand() * 315
    return pine(x, 748 - (x - 1250) * 0.29, 16 + rand() * (x - 1194) * 0.64, '#091f27')
  })
const landscape =
  sky +
  mountains +
  valley +
  near +
  '<rect filter="url(#paper)" width="1500" height="850" opacity=".17" style="mix-blend-mode:soft-light"/>'
get('land').innerHTML = '<svg viewBox="0 0 1500 850" preserveAspectRatio="none">' + landscape + '</svg>'
const narrow = matchMedia('(max-width:620px)')
function frame() {
  const svg = get('land').firstElementChild
  svg.setAttribute('viewBox', narrow.matches ? '595 0 825 850' : '0 0 1500 850')
}
narrow.onchange = frame
frame()
// The panorama can widen or tighten with the cover. Keep the sun round.
const sun = get('land').querySelector('ellipse')
const cover = get('land').querySelector('svg')
new ResizeObserver(() => {
  const x = cover.clientWidth / cover.viewBox.baseVal.width
  const y = cover.clientHeight / 850
  if (!x || !y) return
  const radius = Math.min(x, y) * 164
  sun.setAttribute('rx', radius / x)
  sun.setAttribute('ry', radius / y)
}).observe(cover)
