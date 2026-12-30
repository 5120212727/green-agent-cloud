export function Landscape() {
  return (
    <svg
      className="landscape"
      aria-hidden="true"
      viewBox="0 0 600 240"
      preserveAspectRatio="xMaxYMax slice"
    >
      <defs>
        <linearGradient id="range" x2="1" y2=".3">
          <stop stopColor="#9dd6b8" />
          <stop offset="1" stopColor="#328775" />
        </linearGradient>
        <linearGradient id="fog">
          <stop stopColor="#e6f5eb" />
          <stop offset="1" stopColor="#e6f5eb" stopOpacity="0" />
        </linearGradient>
      </defs>
      <circle cx="448" cy="85" r="48" fill="#fff4ca" />
      <path
        fill="#bfded0"
        d="M0 198L140 145 195 153 270 105 312 118 369 88 460 128 550 72 600 89V240H0Z"
      />
      <path
        fill="#8ec9af"
        d="M0 214L168 163 228 174 311 131 369 152 506 95 562 111 600 88V240H0Z"
      />
      <path fill="url(#range)" d="M0 230 Q154 122 284 177T600 125V240H0Z" />
      <path fill="#226b5d" d="M174 240Q260 216 333 217T600 153V240Z" />
      {Array.from({ length: 56 }, (_, i) => {
        const x = 322 + i * 5.2,
          h = 9 + Math.sin(i * 83) ** 2 * 23;
        return (
          <path
            key={i}
            transform={
              "translate(" + x + " " + (227 - 65 * ((x - 322) / 280) ** 2) + ")"
            }
            fill="#226b5d"
            d={"M-7 1L0 -" + h + "L7 1Z"}
          />
        );
      })}
      <path
        d="M179 182 L282 115 370 139 473 58 558 93"
        fill="none"
        stroke="white"
        strokeWidth="2"
        strokeDasharray="5 5"
      />
      {[
        [282, 115],
        [370, 139],
        [473, 58],
        [558, 93],
      ].map(([x, y]) => (
        <g key={x}>
          <circle cx={x} cy={y} r="13" fill="#ffffff66" />
          <circle
            cx={x}
            cy={y}
            r="7"
            fill="#168067"
            stroke="white"
            strokeWidth="3"
          />
        </g>
      ))}
      <rect width="250" height="240" fill="url(#fog)" />
    </svg>
  );
}
