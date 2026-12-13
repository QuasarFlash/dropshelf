// Monthly active households, in thousands.
const counts = [386, 412, 437, 482, 518, 557, 594, 633, 782, 921, 1028, 1140]
const months = [
  'January',
  'February',
  'March',
  'April',
  'May',
  'June',
  'July',
  'August',
  'September',
  'October',
  'November',
  'December',
]
const bars = get('bars')
function selectMonth(i) {
  get('number').textContent = (counts[i] * 1000).toLocaleString('en-US')
  get('month').textContent = months[i]
  ;[...bars.children].forEach((b, j) => b.setAttribute('aria-pressed', i === j))
}
counts.forEach((n, i) => {
  const b = document.createElement('button')
  b.setAttribute('aria-label', months[i] + ', ' + (n * 1000).toLocaleString('en-US') + ' households')
  b.innerHTML = '<i style="height:' + n / 13 + '%;--i:' + i + '"></i>' + months[i][0]
  if (i === 10) b.className = 'launch'
  b.onpointerenter = (e) => {
    if (e.pointerType === 'mouse') selectMonth(i)
  }
  b.onclick = () => selectMonth(i)
  b.onfocus = () => selectMonth(i)
  bars.append(b)
})
selectMonth(11)
const watch = new IntersectionObserver(
  (entries) => {
    if (entries[0].isIntersecting) {
      bars.classList.add('reveal')
      watch.disconnect()
    }
  },
  { threshold: 0.2 },
)
watch.observe(bars)
const films = [
  [
    'March',
    'Oregon',
    'Drama',
    'Red Tide',
    'A fishing captain returns to Newport after twenty years. Off the coast of Yaquina Head, she recognizes a voice on the radio.',
    '318,000',
  ],
  [
    'July',
    'California',
    'Documentary',
    'Tahoe',
    'Three generations, one sailboat. A father, daughter, and grandson spend a summer racing together on Lake Tahoe.',
    '476,000',
  ],
  [
    'October',
    'Washington',
    'Thriller',
    'Northbound',
    'The last train to Seattle arrives one car short. A conductor and a local reporter retrace the route through the Cascades.',
    '802,000',
  ],
]
const pr = rng(10458)
const art = [
  '<rect width="800" height="600" fill="#c6442c"/>' +
    ellipse(398, 273, 168, 168, '#f79b4e') +
    many(21, (i) =>
      path(
        '#711923',
        'M0 ' +
          (315 + i * 15) +
          'q' +
          (110 + i * 4) +
          ' ' +
          (-50 + pr() * 100) +
          ' 400 0t400 0v' +
          (2 + i * 0.85) +
          'H0Z',
      ),
    ) +
    path(
      '#341823',
      'M0 477h138l47-23 87 7 36 7h43l-34 22H0zM181 463l16-113h23l16 113zM190 349v-5h34v5zM191 332l18-17 18 17z',
    ) +
    path('#ffd289', 'M198 334h20v8h-20zM219 335l581-74v104z') +
    path('#421724', 'M186 349h44v5h-44zM0 0v416l37-28 19-76 18-24 57 44 60-39L79 0z'),
  '<rect width="800" height="600" fill="#336d61"/>' +
    ellipse(631, 135, 76, 76, '#fff2a5') +
    many(9, (i) =>
      path(
        '#0c3a38',
        'M0 ' +
          (320 + i * 32) +
          'Q160 ' +
          (170 + i * 34) +
          ' 420 ' +
          (292 + i * 28) +
          'T800 ' +
          (265 + i * 30) +
          'V600H0Z',
      ),
    ) +
    many(45, () => pine(pr() * 217, 474, 190 + pr() * 338, '#092e30')) +
    path('#7dbbab', 'M0 448H800V600H0Z') +
    many(135, () => ellipse(pr() * 800, 450 + 145 * pr(), 3 + pr() * 54, 0.4 + pr() * 2, '#f9e295', 0.53)) +
    sail(587, 508, 1.7),
  '<rect width="800" height="600" fill="#234272"/>' +
    many(209, () => ellipse(pr() * 800, pr() * 305, pr() * 2, pr() * 2, '#eef1f8')) +
    ellipse(366, 231, 107, 107, '#99a8d5') +
    crags(
      '#0b2341',
      [
        [0, 200],
        [104, 109],
        [238, 261],
        [346, 277],
        [410, 375],
        [682, 182],
        [766, 144],
        [800, 86],
      ],
      600,
      10,
    ) +
    crags(
      '#375784',
      [
        [0, 326],
        [112, 422],
        [189, 475],
        [445, 403],
        [576, 365],
        [814, 249],
      ],
      604,
    ) +
    path('#071933', 'M0 517 800 386V600H0Z') +
    many(8, (i) => path('#ed8e3c', 'M' + (20 + i * 92) + ' ' + (504 - i * 15) + 'l76-12v12l-76 13z')) +
    path('#f3d5a5', 'M748 379l52-27v41z'),
]
let index = 0
function premiere(i) {
  index = (i + films.length) % films.length
  const [month, place, genre, title, story, viewers] = films[index]
  get('picture').innerHTML = '<svg viewBox="0 0 800 600" preserveAspectRatio="xMidYMid slice">' + art[index] + '</svg>'
  get('genre').textContent = 'Bayview original'
  get('film').textContent = title
  get('sequence').textContent = [month, place, genre].join(' / ')
  get('name').textContent = title
  get('synopsis').textContent = story
  get('viewers').textContent = viewers
  ;[...get('steps').children].forEach((b, j) => b.setAttribute('aria-pressed', j === index))
}
films.forEach((film, i) => {
  const b = document.createElement('button')
  b.setAttribute('aria-label', film[3])
  b.onclick = () => premiere(i)
  get('steps').append(b)
})
get('next').onclick = () => premiere(index + 1)
get('prev').onclick = () => premiere(index - 1)
premiere(0)
// One thousand hours per unit.
const markets = [
  ['California', 24780, '#006a5e'],
  ['Washington', 8820, '#e05633'],
  ['Oregon', 5040, '#33597e'],
  ['Hawaii', 2100, '#ae7236'],
  ['Alaska', 1260, '#845091'],
]
const total = markets.reduce((n, [, v]) => n + v, 0)
function selectCountry(i) {
  get('country').textContent = markets[i][0]
  get('hours').textContent = (markets[i][1] / 1000).toFixed(2)
  ;[...get('countries').children].forEach((b, j) => b.setAttribute('aria-pressed', i === j))
  ;[...get('rings').children].forEach((p, j) => (p.style.opacity = j === i ? 1 : 0.36))
}
let offset = 0
const point = (r, t) => [r * Math.sin(2 * Math.PI * t), -r * Math.cos(2 * Math.PI * t)].join(' ')
markets.forEach(([name, count, color], i) => {
  const share = count / total
  const b = document.createElement('button')
  b.innerHTML = name + '<b>' + Math.round(share * 100) + '%</b>'
  b.style.setProperty('--c', color)
  b.onclick = () => selectCountry(i)
  get('countries').append(b)
  const region = document.createElementNS('http://www.w3.org/2000/svg', 'g')
  region.innerHTML = many(Math.round(240 * share), (j) => {
    const a = offset + j / 240
    const radius = 157 + 7 * Math.cos(a * 12 * Math.PI)
    return path(
      color,
      'M' + point(93, a) + 'L' + point(radius, a) + 'L' + point(radius, a + 0.003) + 'L' + point(93, a + 0.003) + 'Z',
    )
  })
  region.onclick = () => selectCountry(i)
  get('rings').append(region)
  offset += share
})
selectCountry(0)
