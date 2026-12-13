// A two-color bridge over the bay. The two cable planes meet the deck in perspective.
;(() => {
  let seed = 31415
  const rnd = () => (seed = (1664525 * seed + 1013904223) >>> 0) / 4294967296
  const repeat = (n, fn) => Array.from({ length: n }, (_, i) => fn(i)).join('')
  function hill(color, points, base = 420) {
    let d = 'M' + points[0]
    for (let i = 1; i < points.length; i++) {
      const [x, y] = points[i - 1],
        [end, top] = points[i]
      for (let j = x + 2; j < end; j += 2)
        d += ' L' + j + ' ' + Math.round(y + ((top - y) * (j - x)) / (end - x) + rnd() * 3 - 1.5)
      d += ' L' + end + ',' + top
    }
    return '<path d="' + d + 'V' + base + 'H' + points[0][0] + 'Z" fill="' + color + '"/>'
  }
  function boat(x, y, s) {
    return `<g transform="translate(${x} ${y}) scale(${s})"><path d="M-5 2l-78 3 80 1 18 1 28-4Z" fill="#fff4c9" opacity=".85"/><path d="M0 -57V3" stroke="#164a58" stroke-width="2"/><path d="M-3 -53 Q-24 -25 -27 -5 L-3 -6Z" fill="#fff7dd"/><path d="M3 -44 20 -6H3Z" fill="#ffcf88"/><path d="M-27 -3H24L17 3H-18Z" fill="#133e52"/><path d="M0 -57 -12 -54 0 -51Z" fill="#cb4828"/></g>`
  }
  function tower(x, y, s) {
    return `<g transform="translate(${x} ${y}) scale(${s})">
  <path d="M-47 15H38L46 30 -39 31Z" fill="#802f29"/>
  ${[22, 49, 81, 116, 157, 209, 249].map((h, i) => `<path d="M-34 ${h}H32V${h + 9}H-34Z" fill="#9d382a"/><path fill="#dc4e2d" d="M-34 ${h - 2}H26V${h + 4}H-34Z"/><path stroke="#f89554" d="M-32 ${h - 2}H26"/>`).join('')}
  ${[-34, 33].map((z) => `<g transform="translate(${z} 0)"><path d="M-6 0H6L12 5 17 286H-13Z" fill="#842e26"/><path fill="#d84427" d="M-7 1H6L9 286H-13Z"/><path d="M-7 1 -4 1 -7 286 -13 286Z" fill="#f6793e"/><path stroke="#a63927" stroke-width="2" d="M1 20 -1 280"/><path d="M-7 5H7M-7 10H7" stroke="#922a20" stroke-width="2"/><path fill="#c3482b" d="M-15 235H15V286H-15Z"/></g>`).join('')}
  <path d="M-58 274H54L63 282V296H-58Z" fill="#324652"/><path d="M-58 274H47V293H-58Z" fill="#a2563a"/><path d="M-58 274H47V278H-58Z" fill="#d67448"/>
  </g>`
  }
  const deck = (x) => 245 - x * 0.104
  function cables(dx, c) {
    const anchor = [
      [-5, 244],
      [276 + dx * 0.54, 129],
      [600 + dx, 29],
      [844, 134],
    ]
    return anchor
      .slice(0, -1)
      .map(([x, y], i) => {
        const [end, ey] = anchor[i + 1],
          n = [16, 25, 13][i],
          h = [55, 96, 51][i]
        const point = (t) => [x + (end - x) * t, y + (ey - y) * t + 4 * h * t * (1 - t)]
        return (
          '<g stroke="' +
          c +
          '" fill="none"><path stroke-width="' +
          (i === 0 ? 2 : 3.5) +
          '" d="M' +
          x +
          ' ' +
          y +
          'Q' +
          (x + end) / 2 +
          ' ' +
          ((ey + y) / 2 + 2 * h) +
          ' ' +
          end +
          ' ' +
          ey +
          '"/>' +
          repeat(n, (j) => {
            const [a, b] = point(j / n)
            return '<path stroke-width="' + (i === 0 ? 0.75 : 1.15) + '" d="M' + a + ' ' + b + 'V' + deck(a) + '"/>'
          }) +
          '</g>'
        )
      })
      .join('')
  }
  const backdrop = `<defs>
 <linearGradient id="sky" x2=".05" y2="1"><stop stop-color="#85cdd2"/><stop offset=".41" stop-color="#fee0a3"/><stop offset=".68" stop-color="#ffb777"/></linearGradient>
 <linearGradient id="water" x2="0" y2="1"><stop stop-color="#6bb6af"/><stop offset=".6" stop-color="#248692"/><stop offset="1" stop-color="#175870"/></linearGradient>
 <linearGradient id="haze"><stop stop-color="#faf0d5"/><stop offset=".12" stop-color="#faf0d5" stop-opacity=".94"/><stop offset=".38" stop-color="#faf0d5" stop-opacity="0"/></linearGradient>
 <filter id="noise"><feTurbulence type="fractalNoise" baseFrequency=".65" numOctaves="3" stitchTiles="stitch"/></filter>
 </defs>
 <rect width="800" height="420" fill="url(#sky)"/><circle cx="427" cy="128" r="89" fill="#fffbde"/>
 <g fill="#fffae4" opacity=".85"><path d="M128 92q22-5 54-5 28-33 57-16 21-8 31 9l97 3-118 7zM516 100l93-7q22-23 42-11 28-33 59-4 27 0 32 12l116 3zM443 114l180-3-102 7zM322 56l86-2-48 5z"/></g>
 <path d="M321 39q8-2 14 4 4-9 11-10M276 63q10-4 18 4 2-7 10-10M352 66q6-4 13 2 5-6 9-6" fill="none" stroke="#194c55" stroke-width="2.5"/>`
  const bay =
    backdrop +
    hill('#c99177', [
      [0, 236],
      [138, 195],
      [192, 169],
      [239, 189],
      [300, 168],
      [336, 197],
      [380, 187],
      [433, 203],
      [530, 172],
      [580, 192],
      [697, 119],
      [750, 142],
      [806, 123],
    ]) +
    hill('#687f83', [
      [0, 255],
      [118, 229],
      [172, 208],
      [212, 226],
      [263, 205],
      [298, 215],
      [375, 212],
      [412, 230],
      [470, 217],
      [492, 221],
      [562, 202],
      [636, 210],
      [688, 183],
      [766, 163],
      [806, 173],
    ]) +
    hill('#346c73', [
      [0, 264],
      [132, 263],
      [220, 232],
      [259, 237],
      [312, 248],
      [417, 245],
      [500, 224],
      [554, 237],
      [606, 216],
      [717, 210],
      [790, 172],
      [808, 165],
    ]) +
    '<rect y="251" width="800" height="169" fill="url(#water)"/>' +
    repeat(465, (i) => {
      const y = 252 + rnd() * 170,
        x = i % 3 === 0 ? 427 + (rnd() - 0.5) * (y - 118) : rnd() * 800
      return (
        '<path d="M' +
        x +
        ' ' +
        y +
        'h' +
        (3 + rnd() * 47) +
        '" stroke="' +
        (i % 3 === 0 ? '#ffe6a6' : i % 2 ? '#c7ede1' : '#175e69') +
        '" stroke-width="' +
        (0.5 + rnd() * 2.4) +
        '" opacity="' +
        rnd() * 0.76 +
        '"/>'
      )
    }) +
    cables(33, '#a83f2e') +
    tower(276, 129, 0.54) +
    tower(600, 29, 1) +
    '<path fill="#8c3026" d="M0 244 807 155 807 182 0 250Z"/><path d="M0 244 807 155" stroke="#f98242" stroke-width="6"/><path d="M0 248 807 163" stroke="#d64529" stroke-width="7"/>' +
    repeat(65, (i) => {
      let x = i * 13,
        y = deck(x)
      return '<path d="M' + x + ' ' + (y - 9) + 'v9" stroke="#6b3b2a" stroke-width="1.2"/>'
    }) +
    cables(-34, '#ca4224') +
    '<path d="M0 235 808 151" stroke="#ad3d29" stroke-width="1.3"/>' +
    hill(
      '#1b6269',
      [
        [0, 257],
        [119, 229],
        [170, 221],
        [193, 238],
        [240, 243],
        [303, 274],
        [363, 290],
      ],
      292,
    )
  const foreground =
    boat(453, 320, 0.93) +
    boat(357, 353, 0.52) +
    boat(230, 363, 1.18) +
    hill('#14535b', [
      [461, 420],
      [486, 389],
      [567, 380],
      [581, 356],
      [640, 335],
      [699, 273],
      [734, 244],
      [744, 211],
      [805, 177],
    ]) +
    hill('#103b44', [
      [205, 424],
      [411, 404],
      [445, 395],
      [523, 400],
      [585, 376],
      [662, 358],
      [679, 331],
      [712, 319],
      [752, 267],
      [805, 253],
    ]) +
    repeat(58, (i) => {
      const x = 556 + 245 * rnd(),
        y = 435 - (x - 557) * 0.47 + rnd() * 38,
        h = 20 + rnd() * 48
      return (
        '<g transform="translate(' +
        x +
        ' ' +
        y +
        ') rotate(' +
        (rnd() * 64 - 32) +
        ')"><path d="M0 0Q-3 -20 0 -' +
        h +
        'M0 -8Q0 -29 18 -28ZM0 -12Q-4 -34 -17 -27Z" fill="#56957b" stroke="#559378" stroke-width="1.8"/><path d="M0 0Q-13 -3 -10 -15Q-3 -12 0 -17Q3 -13 10 -15Q11 -3 0 0" fill="' +
        (i % 3 ? '#ff9f2c' : '#f56a31') +
        '" transform="translate(0 -' +
        h +
        ') scale(' +
        (rnd() * 0.68 + 0.36) +
        ')"/></g>'
      )
    }) +
    '<path fill="url(#haze)" d="M0 0H800V420H0z"/><rect width="800" height="420" filter="url(#noise)" opacity=".2" style="mix-blend-mode:multiply"/>'
  document.getElementById('bay').innerHTML = bay + foreground
})()
