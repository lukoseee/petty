import { useId } from 'react'

/**
 * Petty's mark: a Nettur petti, the Kerala jewellery box (petti is Malayalam
 * for box), in one colour (currentColor): hipped lid with brass strips, rim,
 * keyhole and feet. Engraved faintly on its front, small enough to need a
 * close look, is പെട്ടി (Noto Sans Malayalam Bold, as outlines, so it does
 * not depend on an installed font).
 */
export function LogoMark({ className = 'h-6 w-6' }: { className?: string }) {
  const id = useId()
  return (
    <svg viewBox="0 0 32 32" className={className} aria-hidden>
      <defs>
        <mask id={`${id}l`} maskUnits="userSpaceOnUse" x="0" y="0" width="32" height="32">
          <rect width="32" height="32" fill="#fff" />
          <path d="M9.6 9.3 5.2 13.6M22.4 9.3l4.4 4.3" stroke="#000" strokeWidth=".7" strokeLinecap="round" />
        </mask>
        <mask id={`${id}b`} maskUnits="userSpaceOnUse" x="0" y="0" width="32" height="32">
          <rect width="32" height="32" fill="#fff" />
          <path fill="#a6a6a6" transform="translate(12.604 25.103) scale(0.00259)" d={PETTI} />
          <path fill="#000" d="M16 18.7a1 1 0 0 1 .52 1.86l.36 1.64h-1.76l.36-1.64A1 1 0 0 1 16 18.7Z" />
        </mask>
      </defs>
      <g fill="currentColor">
        <rect x="9" y="6.4" width="14" height="1.7" rx=".85" opacity=".55" />
        <path d="M9.4 8.9h13.2c.3 0 .5.1.7.3l5.2 4.9c.4.4.1 1-.4 1H3.9c-.5 0-.8-.6-.4-1l5.2-4.9c.2-.2.4-.3.7-.3Z" mask={`url(#${id}l)`} />
        <rect x="2.4" y="15.7" width="27.2" height="2" rx="1" opacity=".55" />
        <rect x="3.4" y="18.3" width="25.2" height="8.6" rx="1.5" mask={`url(#${id}b)`} />
        <rect x="4.4" y="26.9" width="3.4" height="2" rx=".7" opacity=".55" />
        <rect x="24.2" y="26.9" width="3.4" height="2" rx=".7" opacity=".55" />
      </g>
    </svg>
  )
}

export function Logo({ className = '' }: { className?: string }) {
  return (
    <span className={`inline-flex items-center gap-2 text-ink-100 ${className}`}>
      <LogoMark className="h-[1.25em] w-[1.25em]" />
      <span className="font-semibold tracking-[-0.03em]">petty</span>
    </span>
  )
}

/** പെട്ടി in font units, laid out by HarfBuzz. */
const PETTI =
  'M268 12Q207 12 154 -14Q102 -41 70 -97Q37 -153 37 -243Q37 -341 84 -416Q131 -490 216 -532Q302 -574 419 -574Q531 -574 605 -535Q679 -496 716 -430Q752 -363 752 -280Q752 -213 732 -160Q712 -108 677 -66Q642 -25 596 12L500 -64Q530 -94 553 -124Q576 -155 589 -192Q602 -229 602 -279Q602 -363 552 -415Q502 -467 404 -467Q324 -467 268 -428Q211 -388 187 -325Q209 -335 234 -341Q260 -347 289 -347Q376 -347 422 -300Q469 -253 469 -174Q469 -87 416 -38Q363 12 268 12ZM255 -247Q213 -247 172 -219Q176 -145 201 -116Q226 -88 262 -88Q327 -88 327 -166Q327 -204 310 -226Q292 -247 255 -247Z M1054 -362Q1135 -362 1186 -334Q1238 -305 1262 -262Q1287 -218 1287 -171Q1287 -153 1284 -136Q1280 -119 1275 -105H1553V-562H1700V0H1162L1110 -58Q1122 -75 1133 -100Q1144 -126 1144 -161Q1144 -202 1122 -230Q1100 -258 1055 -258Q1009 -258 986 -230Q964 -203 964 -162Q964 -121 978 -94Q993 -67 1009 -44L895 12Q858 -29 838 -72Q818 -115 818 -170Q818 -228 848 -271Q878 -314 931 -338Q984 -362 1054 -362Z M2075 252Q1984 252 1912 233Q1839 214 1777 181L1835 85Q1888 113 1942 128Q1995 144 2065 144Q2138 144 2169 124Q2200 105 2200 73Q2200 47 2184 28Q2167 8 2138 -2Q2117 0 2093 0H1798V-105H2070Q2117 -105 2144 -110Q2170 -116 2183 -130Q2197 -146 2197 -171Q2197 -184 2192 -196Q2186 -208 2173 -216Q2160 -224 2142 -228Q2124 -231 2089 -231H2052Q1971 -231 1913 -246Q1855 -262 1825 -297Q1809 -316 1800 -341Q1791 -366 1791 -398Q1791 -473 1856 -524Q1921 -574 2057 -574Q2152 -574 2228 -554Q2304 -534 2354 -507L2294 -412Q2243 -438 2190 -452Q2138 -466 2067 -466Q2000 -466 1970 -448Q1940 -429 1940 -401Q1940 -376 1956 -361Q1972 -347 2000 -343Q2027 -339 2070 -339H2102Q2187 -339 2236 -322Q2285 -304 2314 -272Q2331 -253 2338 -226Q2346 -200 2346 -171Q2346 -98 2284 -51Q2313 -29 2330 2Q2346 33 2346 75Q2346 153 2280 202Q2213 252 2075 252Z M2354 -851Q2443 -851 2495 -816Q2529 -794 2548 -764Q2568 -733 2577 -684Q2586 -636 2586 -557V0H2438V-534Q2438 -609 2433 -652Q2428 -695 2413 -716Q2403 -730 2389 -738Q2375 -746 2352 -746Q2326 -746 2305 -729Q2284 -712 2284 -676Q2284 -657 2289 -640L2145 -623Q2137 -649 2137 -677Q2137 -735 2166 -774Q2194 -812 2243 -832Q2292 -851 2354 -851Z'
