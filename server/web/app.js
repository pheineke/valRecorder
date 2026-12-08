// Shared helpers for all pages.
const $ = (s, el = document) => el.querySelector(s);
// Pages marked <html lang="en"> (the dashboard) get English labels.
const EN = document.documentElement.lang === "en";
const LOCALE = EN ? "en-GB" : "de-DE";

function header(active) {
  const ic = p => `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${p}</svg>`;
  // The brand leads back to the dashboard; the other pages are icons.
  const links = [
    ["/download", EN ? "Windows app" : "Windows-Programm", ic('<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4M12 7v5m-2.500-2 2.500 2.500 2.500-2.500"/>')],
    ["/settings", EN ? "Settings" : "Einstellungen", ic('<circle cx="12" cy="12" r="3"/><path d="M19.400 15a1.700 1.700 0 0 0 .300 1.800l.100.100a2 2 0 1 1-2.800 2.800l-.100-.100a1.700 1.700 0 0 0-1.800-.300 1.700 1.700 0 0 0-1 1.500V21a2 2 0 1 1-4 0v-.100a1.700 1.700 0 0 0-1.100-1.500 1.700 1.700 0 0 0-1.800.300l-.100.100a2 2 0 1 1-2.800-2.800l.100-.100a1.700 1.700 0 0 0 .300-1.800 1.700 1.700 0 0 0-1.500-1H3a2 2 0 1 1 0-4h.100a1.700 1.700 0 0 0 1.500-1.100 1.700 1.700 0 0 0-.300-1.800l-.100-.100a2 2 0 1 1 2.800-2.800l.100.100a1.700 1.700 0 0 0 1.800.300H9a1.700 1.700 0 0 0 1-1.500V3a2 2 0 1 1 4 0v.100a1.700 1.700 0 0 0 1 1.500 1.700 1.700 0 0 0 1.800-.300l.100-.100a2 2 0 1 1 2.800 2.800l-.100.100a1.700 1.700 0 0 0-.300 1.800V9a1.700 1.700 0 0 0 1.500 1H21a2 2 0 1 1 0 4h-.100a1.700 1.700 0 0 0-1.500 1z"/>')],
  ];
  // Settings and the app page are side trips: on them their own icon becomes ×,
  // which leads back to the page they were opened from (remembered per tab).
  const side = links.some(([href]) => href === active);
  const back = sessionStorage.getItem("return-to") || "/";
  const close = EN ? "Close" : "Schließen";
  const nav = links.map(([href, t, svg]) => href === active
    ? `<a href="${esc(back)}" class="close" title="${close}" aria-label="${close} (${t})">${ic('<path d="M18 6 6 18M6 6l12 12"/>')}</a>`
    : `<a href="${href}" title="${t}" aria-label="${t}">${svg}</a>`).join("");
  document.body.insertAdjacentHTML("afterbegin",
    `<header class="top"><a class="brand" href="/">ValRecorder</a><nav>${nav}</nav></header>`);
  if (!side) document.addEventListener("click", e => {
    const a = e.target.closest("a[href]");
    if (a && links.some(([href]) => a.getAttribute("href") === href))
      sessionStorage.setItem("return-to", location.pathname + location.search + location.hash);
  });
}

function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

function fmtDuration(sec) {
  sec = Math.round(sec || 0);
  const h = Math.floor(sec / 3600), m = Math.floor(sec / 60) % 60, s = sec % 60;
  return h ? `${h}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}` : `${m}:${String(s).padStart(2, "0")}`;
}

function fmtSize(b) {
  if (!b) return "";
  return b > 1 << 30 ? (b / (1 << 30)).toFixed(1).replace(".", ",") + " GB" : Math.round(b / (1 << 20)) + " MB";
}

function fmtTime(d) { return d.toLocaleTimeString(LOCALE, { hour: "2-digit", minute: "2-digit" }); }

function dayLabel(d) {
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const day = new Date(d); day.setHours(0, 0, 0, 0);
  const diff = Math.round((today - day) / 86400000);
  if (diff === 0) return EN ? "Today" : "Heute";
  if (diff === 1) return EN ? "Yesterday" : "Gestern";
  return d.toLocaleDateString(LOCALE, { weekday: "long", day: "numeric", month: "long", year: today.getFullYear() === d.getFullYear() ? undefined : "numeric" });
}

function result(v) {
  if (v.match?.result) return v.match.result;
  if (!v.rounds?.length && !v.ally && !v.enemy) return "none";
  if (v.ally > v.enemy) return "win";
  if (v.ally < v.enemy) return "loss";
  return "draw";
}

function scoreHTML(v) {
  const r = result(v);
  if (r === "none") return `<span class="score none" aria-label="Kein Spielstand">–</span>`;
  const word = { win: "Sieg", loss: "Niederlage", draw: "Unentschieden" }[r];
  return `<span class="score ${r}" aria-label="${word} ${v.ally} zu ${v.enemy}">${v.ally}:${v.enemy}</span>`;
}

function statusBadge(v) {
  if (v.status === "recording") return `<span class="badge live"><span class="dot"></span>LIVE</span>`;
  if (v.status === "finalizing") return `<span class="badge busy">${EN ? "finalizing" : "wird fertiggestellt"}</span>`;
  if (v.status === "error") return `<span class="badge err">${EN ? "Error" : "Fehler"}</span>`;
  return "";
}

function title(v) { return v.map || (v.source === "obs" ? "OBS-Stream" : "Valorant"); }

const queueNames = { competitive: "Competitive", unrated: "Unrated", deathmatch: "Deathmatch", swiftplay: "Swiftplay",
  spikerush: "Spike Rush", ggteam: "Escalation", hurm: "Team Deathmatch", premier: "Premier", newmap: EN ? "New Map" : "Neue Map" };
function modeName(v) { return queueNames[v.match?.queue] || v.mode || ""; }
function agentImg(v, cls = "agent") {
  if (v.match?.agent) return `<img class="${cls}" src="/agents/${esc(v.match.agent)}.png" alt="${esc(v.match.agent_name || "Agent")}" loading="lazy">`;
  return `<span class="${cls} none" aria-hidden="true">${esc(title(v).slice(0, 1))}</span>`;
}
function fmtKD(k, d) { return (d ? k / d : k).toFixed(1).replace(".", ","); }
