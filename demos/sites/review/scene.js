// A pair of landscape prints. Reproducible ripples, stars and ridgelines.
{
  let seed = 42792
  const random = () => (seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0) / 4294967296
  function line(points) {
    const dots = []
    for (let i = 1; i < points.length; i++) {
      const [a, b] = points[i - 1],
        [x, y] = points[i]
      const n = Math.ceil(Math.hypot(x - a, y - b) / 5)
      for (let j = 0; j < n; j++) dots.push([a + ((x - a) * j) / n, b + ((y - b) * j) / n + (random() - 0.5) * 6])
    }
    return dots.map(([x, y]) => x.toFixed(1) + ',' + y.toFixed(1)).join(' ')
  }
  function ridge(fill, points, base = 600) {
    return (
      '<polygon fill="' +
      fill +
      '" points="' +
      points[0][0] +
      ',' +
      base +
      ' ' +
      line(points) +
      ' ' +
      points.at(-1)[0] +
      ',' +
      base +
      '"/>'
    )
  }
  function gradient(id, colors, end = 'x2="0" y2="1"') {
    return (
      '<linearGradient id="' +
      id +
      '" ' +
      end +
      '>' +
      colors.map((c, i) => '<stop stop-color="' + c + '" offset="' + i / (colors.length - 1) + '"/>').join('') +
      '</linearGradient>'
    )
  }
  function scene(el, defs, draw) {
    el.innerHTML =
      '<svg viewBox="0 0 960 540" preserveAspectRatio="xMidYMid slice"><defs>' + defs + '</defs>' + draw + '</svg>'
  }
  const repeat = (n, fn) => Array.from({ length: n }, (_, i) => fn(i)).join('')

  // The Santa Cruz boardwalk in silhouette against the Pacific.
  function palm(x, y, h) {
    return (
      '<g transform="translate(' +
      x +
      ' ' +
      y +
      ') scale(' +
      h / 100 +
      ')" fill="#101a2b">' +
      '<path d="M-7 8Q9-42 0-98H3Q13-48 3 8Z"/>' +
      repeat(
        8,
        (i) =>
          '<path transform="translate(0 -98) rotate(' +
          (i * 41 - 144) +
          ')" d="M-1 0Q23-12 46 12L34 6 35 10 26 3 27 7 16 2 6 1Z"/>',
      ) +
      '</g>'
    )
  }
  const wheel =
    '<g stroke="#492543" fill="none"><circle cx="785" cy="254" r="70" stroke-width="4"/>' +
    '<circle cx="785" cy="254" r="60" stroke-width="2"/>' +
    '<path d="M755 355 785 254 812 355" stroke-width="8"/>' +
    repeat(16, (i) => {
      const a = (i * Math.PI) / 8
      const x = 785 + Math.cos(a) * 71,
        y = 254 + Math.sin(a) * 71
      return (
        '<path d="M785 254L' +
        x +
        ' ' +
        y +
        '" stroke-width="1.8"/>' +
        '<rect fill="#6c2f4a" x="' +
        (x - 5) +
        '" y="' +
        y +
        '" width="11" height="11" rx="3"/>' +
        '<circle fill="#ffe29f" cx="' +
        x +
        '" cy="' +
        (y + 3) +
        '" r="2"/>'
      )
    }) +
    '<circle cx="785" cy="254" r="9" fill="#512746"/></g>'
  const base = '<rect width="960" height="540" fill="url(#sky)"/>'
  scene(
    document.querySelector('.sunset .scene'),
    gradient('sky', ['#765079', '#e77b71', '#ffbc7f', '#ffd9a0', '#ef9570']) +
      gradient('water', ['#ed9c7e', '#a96579', '#3c4b71']) +
      gradient('mist', ['#10182e', '#10182edd', '#10182ea9', '#10182e00', '#10182e00'], 'x2="1" y2="0"') +
      '<radialGradient id="glow"><stop stop-color="#fff9aa" stop-opacity=".85"/><stop offset="1" stop-color="#ffaf85" stop-opacity="0"/></radialGradient>',
    base +
      '<circle fill="url(#glow)" r="340" cx="700" cy="208"/><circle fill="#fff3b4" r="89" cx="700" cy="208"/>' +
      repeat(
        22,
        () =>
          '<ellipse fill="#ffe2a9" opacity=".21" cx="' +
          random() * 960 +
          '" cy="' +
          (60 + random() * 185) +
          '" rx="' +
          (10 + random() * 100) +
          '" ry="' +
          random() * 2.5 +
          '"/>',
      ) +
      ridge('#de806e', [
        [0, 210],
        [410, 264],
        [538, 323],
        [631, 344],
        [715, 338],
        [797, 298],
        [886, 217],
        [962, 198],
      ]) +
      ridge('#a84a68', [
        [0, 236],
        [324, 254],
        [483, 344],
        [706, 345],
        [881, 305],
        [960, 253],
      ]) +
      '<rect y="344" width="960" height="200" fill="url(#water)"/>' +
      repeat(500, (i) => {
        const y = 344 + random() * 196
        const x = i % 2 ? 700 + (random() - 0.5) * (y - 292) : random() * 960
        return (
          '<path d="M' +
          x +
          ' ' +
          y +
          'h' +
          (5 + random() * 48) +
          '" stroke="' +
          (i % 2 ? '#ffe299' : '#5b4663') +
          '" stroke-width="' +
          random() * 2.8 +
          '" opacity="' +
          random() * 0.78 +
          '"/>'
        )
      }) +
      wheel +
      '<path d="M579 350h382v13H579zM593 344h145v7H593zM836 318l24-20 27 20v36h-51zM604 342v-12h4v12zm20 0v-24h5v24z" fill="#422548"/>' +
      repeat(15, (i) => '<path d="M' + (586 + i * 25) + ' 363v39m1-18 23-21" stroke="#41223e" stroke-width="5"/>') +
      repeat(38, (i) => '<circle cx="' + (587 + i * 10) + '" cy="354" r="1.9" fill="#ffcf89"/>') +
      repeat(
        55,
        () =>
          '<path d="M' +
          (578 + random() * 374) +
          ' ' +
          (397 + random() * 29) +
          'h' +
          random() * 28 +
          '" stroke="#442c52" opacity=".52" stroke-width="2"/>',
      ) +
      ridge('#171d39', [
        [-2, 195],
        [270, 296],
        [368, 340],
        [429, 387],
        [574, 428],
        [607, 465],
        [712, 519],
        [811, 542],
        [960, 568],
      ]) +
      ridge('#101a2b', [
        [779, 548],
        [835, 495],
        [868, 479],
        [915, 432],
        [960, 416],
      ]) +
      palm(926, 453, 320) +
      palm(894, 476, 212) +
      palm(511, 468, 187) +
      '<path d="M760 84q11-4 19 3 5-11 15-12M815 104q5-2 11 2 5-7 11-7M802 56q8-3 12 1 3-5 10-6" fill="none" stroke="#723f55" stroke-width="2.6"/><rect width="960" height="540" fill="url(#mist)"/>',
  )
  scene(
    document.querySelector('.aurora .scene'),
    gradient('polar', ['#051a2d', '#062b44', '#04506a', '#5babaf']) +
      gradient('curtain', ['#09cbae00', '#14caa998', '#54f6bfdd']) +
      gradient('pool', ['#288796', '#06334c', '#0a1c31']) +
      '<radialGradient id="shade"><stop stop-color="#041627" stop-opacity=".68"/><stop offset="1" stop-color="#072036" stop-opacity="0"/></radialGradient>',
    '<rect width="960" height="540" fill="url(#polar)"/>' +
      repeat(
        350,
        () =>
          '<circle fill="white" cx="' +
          random() * 960 +
          '" cy="' +
          random() * 458 +
          '" r="' +
          (0.3 + random() * 1.3) +
          '" opacity="' +
          random() +
          '"/>',
      ) +
      repeat(980, (i) => {
        const y = 195 + 94 * Math.sin(i / 159) + 32 * Math.sin(i / 64) + 4 * Math.cos(i / 19)
        return (
          '<rect x="' +
          i +
          '" y="' +
          (y - 230) +
          '" width="1.5" height="230" fill="url(#curtain)" opacity="' +
          (0.3 + 0.7 * random()) +
          '" transform="skewX(-10)"/>'
        )
      }) +
      '<ellipse cx="485" cy="239" rx="463" ry="302" fill="url(#shade)"/>' +
      ridge('#7fbfc8', [
        [0, 320],
        [48, 251],
        [76, 277],
        [129, 203],
        [197, 342],
        [240, 322],
        [290, 386],
        [393, 423],
        [545, 417],
        [641, 387],
        [680, 337],
        [706, 348],
        [781, 266],
        [813, 292],
        [856, 221],
        [960, 246],
      ]) +
      ridge('#123c59', [
        [0, 345],
        [49, 261],
        [65, 293],
        [130, 213],
        [131, 279],
        [153, 323],
        [156, 301],
        [215, 390],
        [251, 376],
        [392, 452],
        [541, 432],
        [634, 410],
        [687, 360],
        [707, 372],
        [791, 284],
        [779, 319],
        [864, 225],
        [886, 248],
        [960, 257],
      ]) +
      ridge('#478696', [
        [0, 383],
        [210, 372],
        [352, 393],
        [478, 420],
        [571, 412],
        [721, 382],
        [878, 392],
        [961, 365],
      ]) +
      repeat(
        95,
        (i) =>
          '<path d="M' +
          i * 11 +
          ' ' +
          (393 + 19 * Math.sin((i / 45) * Math.PI - 1.5) + random() * 12) +
          'l7-9 3 4 2-5 2 78-16 0Z" fill="' +
          (i % 3 ? '#b0ebe6' : '#87bdcc') +
          '" opacity="' +
          (0.38 + random() * 0.35) +
          '"/>',
      ) +
      '<rect y="444" width="960" height="98" fill="url(#pool)"/>' +
      repeat(
        125,
        () =>
          '<path d="M' +
          random() * 960 +
          ' ' +
          (446 + random() * 94) +
          'h' +
          random() * 73 +
          '" stroke="#5ad9c3" opacity="' +
          random() * 0.28 +
          '"/>',
      ) +
      ridge(
        '#081a2c',
        [
          [0, 226],
          [60, 281],
          [135, 365],
          [208, 403],
          [322, 428],
          [453, 457],
        ],
        456,
      ) +
      ridge(
        '#061c2e',
        [
          [546, 476],
          [670, 453],
          [776, 395],
          [807, 398],
          [890, 354],
          [960, 217],
        ],
        474,
      ) +
      '<path fill="#d3f3f2" d="M326 485l25-17 14 5 26 2 14 9zM571 496l12-16 20-4 13 10 12-2 18 12z"/>' +
      '<path fill="#246584" d="M343 485l8-17 14 5 26 2 14 9zM599 496l4-20 13 10 12-2 18 12z"/>' +
      ridge('#051423', [
        [0, 372],
        [94, 432],
        [159, 493],
        [365, 541],
        [505, 565],
        [678, 549],
        [809, 510],
        [960, 439],
      ]),
  )
}
