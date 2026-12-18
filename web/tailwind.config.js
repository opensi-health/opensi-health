/** Design tokens of OpenSI Health. Built with the standalone Tailwind CLI:
 *  make css   (no Node needed) */
module.exports = {
  content: ["./web/templates/*.html", "./web/static/charts.js", "./internal/web/*.go", "./internal/account/*.go"],
  theme: {
    extend: {
      colors: {
        ground: "#EEF3F1", surface: "#FAFCFB", foot: "#E6EDEA",
        line: { DEFAULT: "#D9E3E0", soft: "#E3EAE8", strong: "#C9D6D2" },
        ink: { DEFAULT: "#17262A", 2: "#2C3D3A", 3: "#3C4E4B" },
        sub: "#4D5F5C",
        accent: { DEFAULT: "#2F6B5E", dark: "#1E4A40", soft: "#9DBFB5" },
        tint: "#DDEBE6", mint: { DEFAULT: "#9FD8C0", ink: "#10201C" },
        night: { DEFAULT: "#17262A", text: "#E8F0ED", sub: "#B5C6C1", soft: "#CFE0DA", code: "#CFE3DC", chip: "#2F4E47" },
        ok: { DEFAULT: "#2E7D5B", bg: "#DCEFE5", fg: "#1F5A40", bar: "#7FB89B" },
        degraded: { DEFAULT: "#B7791F", bg: "#F6EAD2", fg: "#7A4F0A", bar: "#D9A54A" },
        partial: { DEFAULT: "#C9743F", bg: "#F6E1D4", fg: "#8A3D14", bar: "#C9743F" },
        major: { DEFAULT: "#B33A3A", bg: "#F5DADA", fg: "#7F2323", bar: "#B33A3A" },
        nodata: { DEFAULT: "#7C8A87", bg: "#E4E9E7", fg: "#4D5F5C", bar: "#CBD5D2" },
        official: { DEFAULT: "#3B6C8F", bg: "#E6E9F2", fg: "#2E3A5C" },
        crowd: { bg: "#F1E9DF", fg: "#5C4126" },
        // The signed-in app's surfaces (web/static/dash.css), in the same
        // palette so the two never drift apart.
        ui: {
          card: "#FFFFFF", side: "#F3F6F5", faint: "#61716E", hover: "#E7EEEB", thead: "#FBFCFC", sel: "#F7FBF9",
          avatar: "#DCE6E2", "warn-line": "#EBD6AE", "ink-hover": "#26383C", "danger-line": "#E9C4C4",
        },
      },
      fontFamily: {
        head: ["Outfit", "system-ui", "sans-serif"],
        body: ["DM Sans", "system-ui", "sans-serif"],
        mono: ["JetBrains Mono", "ui-monospace", "monospace"],
      },
      // The type scale. Every size on a page is one of these: a template
      // never writes text-[15px] (internal/web/tokens_test.go).
      fontSize: {
        micro: "12px", meta: "13px", ui: "14px", body: "15px", lead: "17px",
        h5: "19px", h4: "22px", h3: "28px", h2: "34px", d3: "40px", d2: "46px", d1: "52px", hero: "68px",
      },
      // Spacing steps the 4px Tailwind scale lacks.
      spacing: {
        0.75: "3px", 1.25: "5px", 2.75: "11px", 4.5: "18px", 5.5: "22px", 6.5: "26px", 7.5: "30px", 13: "52px", 18: "72px", 19: "76px",
        30: "120px", 45: "180px", 50: "200px", 55: "220px", 160: "640px",
      },
      borderRadius: { bar: "3px", chip: "14px", tile: "20px", panel: "28px" },
      letterSpacing: { hero: "-0.025em", display: "-0.02em", heading: "-0.015em", label: "0.08em", eyebrow: "0.14em" },
      lineHeight: { hero: "1.05", display: "1.08", heading: "1.15", read: "1.65" },
      flex: {
        "card-sm": "1 1 180px", card: "1 1 220px", "card-md": "1 1 260px", "card-lg": "1 1 340px", "card-xl": "1 1 420px",
        "fixed": "0 0 120px", "fixed-lg": "0 0 200px",
      },
      maxWidth: {
        page: "1160px", "col-sm": "480px", col: "560px", "col-md": "640px", "col-lg": "720px", "col-xl": "820px",
        "col-2xl": "880px", "col-3xl": "960px",
      },
      boxShadow: {
        card: "0 1px 2px rgba(23,38,42,0.04), 0 12px 40px rgba(23,38,42,0.06)",
        lift: "0 12px 40px rgba(23,38,42,0.06)",
        seg: "0 1px 3px rgba(23,38,42,0.12)",
      },
    },
  },
  // Status classes are built from the status slug at run time, so the scanner
  // cannot see them in the templates.
  safelist: [{ pattern: /^(pill|dot|bar|text-st)-(operational|degraded|partial-outage|major-outage|no-data|ok|partial|major|nodata|tint)$/ }, "notice-ok", "notice-warn"],
  plugins: [],
};
