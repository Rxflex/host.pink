// Производные поля для фильтров каталогов (хостеры, платёжки, защита): регион, цена в рублях, комиссия,
// ключи сортировки. Hugo читает результат как hugo.Data.catalog из .generated/data/catalog.json.
// Исходные карточки в data/*/ не трогаем: тут только то, что из них можно посчитать.
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const ROOT = new URL("..", import.meta.url).pathname.replace(/^\/([A-Z]:)/, "$1");
const OUT = join(ROOT, ".generated", "data");

// Ориентировочные курсы к доллару. Каталог показывает все цены в долларах, чтобы их можно было сравнить
// и отфильтровать; точная цена в исходной валюте остаётся в карточке.
export const RATES = { $: 1, "€": 1.1, "£": 1.3, "¥": 0.14, "₽": 1 / 90, SEK: 0.1, "₺": 0.025 };

// Регионы для фильтра локаций. Порядок — порядок кнопок.
export const REGIONS = [
  ["ru", "Россия", ["RU"]],
  ["eu", "Европа", ["NL", "DE", "FI", "PL", "FR", "GB", "SE", "CH", "AT", "CZ", "LV", "LT", "EE", "RO", "BG", "RS", "IT", "ES", "NO", "DK", "IS", "HU", "SK", "LU", "BE", "PT", "GR", "CY", "IE", "HR", "SI", "MK", "AL", "BA", "ME"]],
  ["cis", "СНГ и Кавказ", ["KZ", "BY", "AM", "GE", "UZ", "KG", "AZ", "MD", "UA"]],
  ["asia", "Азия и Ближний Восток", ["TR", "AE", "IL", "SG", "JP", "HK", "MO", "IN", "PK", "KR", "TW", "VN", "TH", "MY", "ID", "PH", "SA"]],
  ["am", "Америка", ["US", "CA", "BR", "MX", "AR", "CL", "CO", "PE"]],
  ["other", "Другие", ["AU", "ZA", "NG", "KE", "AQ"]],
];
const regionOf = Object.fromEntries(REGIONS.flatMap(([id, , cs]) => cs.map((c) => [c, id])));

// Ценовые ступени, $/мес: «до $3», «до $6», «до $10», дороже
export const PRICE_STEPS = [3, 6, 10];

const load = (dir) =>
  readdirSync(join(ROOT, "data", dir))
    .filter((f) => f.endsWith(".json") && !f.startsWith("_") && !f.startsWith("zz-"))
    .map((f) => JSON.parse(readFileSync(join(ROOT, "data", dir, f), "utf8")));

const alive = (list) => (list ?? []).filter((x) => x.check !== "outdated");

// "24.09.2026" | "2026-09-24" → 20260924
function dateKey(s) {
  if (!s) return 0;
  let m = /^(\d{2})\.(\d{2})\.(\d{4})/.exec(s);
  if (m) return +`${m[3]}${m[2]}${m[1]}`;
  m = /^(\d{4})-(\d{2})(?:-(\d{2}))?/.exec(s);
  if (m) return +`${m[1]}${m[2]}${m[3] ?? "01"}`;
  return 0;
}

// Суммы, которые не цена сервера: допы, смена IP, перепродажа аккаунтов и подсетей, трафик сверху, защита отдельно.
// Проверяем не всю строку, а кусок перед суммой до ближайшей запятой или точки с запятой.
const NOT_SERVER = /(доп\.|дополнительн|смена ip|сохранить ip|рулетк|подсет|ipv4 —|сверх|за (?:1 )?тб|за гб|\/[тг]б|снапшот|было|холд|канал 1|гарантированный канал|cdn|ресурс)/i;
// Целые строки не про аренду сервера: перепродажа аккаунтов, IP и подсетей
const NOT_SERVER_LINE = /(рынок|аккаунт|\d+\.\d+\.\d+\.\d+\/\d+)/i;
// У хостеров строка, которая начинается с анти-DDoS, — цена допуслуги, а не сервера
const DDOS_LINE = /^\s*(анти-?ddos|защита от ddos)/i;
const NUM = String.raw`(\d[\d\s]*(?:[.,]\d+)?)`;
const CUR = String.raw`(₽|руб\.?|€|\$|£|¥|SEK|₺)`;
const PRICE_RE = new RegExp(String.raw`(?:${CUR}\s?${NUM}|${NUM}\s?(тыс\.?\s?)?${CUR})(\s?(?:\/|в |за |per )\s?(мес|месяц|год|день|сут(?:ки)?|час|30 дней|3 мес|квартал|тб|гб))?`, "gi");

// Минимальная месячная цена сервера в долларах из строк вида «1 vCPU / 2 ГБ — 5,93 €/мес»
export function minMonthly(prices, { server = true } = {}) {
  let best = null;
  for (const p of alive(prices)) {
    for (const text of (p.text ?? "").split(";")) {
    if (NOT_SERVER_LINE.test(text) || (server && DDOS_LINE.test(text))) continue;
    for (const m of text.matchAll(PRICE_RE)) {
      const before = text.slice(0, m.index);
      const cut = Math.max(before.lastIndexOf(";"), before.lastIndexOf(", "), before.lastIndexOf("("), before.lastIndexOf("|"));
      if (NOT_SERVER.test(before.slice(cut + 1) + m[0])) continue;
      const cur = (m[1] ?? m[5] ?? "").replace(/руб\.?/i, "₽");
      let n = parseFloat((m[2] ?? m[3]).replace(/\s/g, "").replace(",", "."));
      if (!Number.isFinite(n) || !RATES[cur]) continue;
      if (m[4]) n *= 1000;
      const per = (m[7] ?? "").toLowerCase();
      if (/час|день|сут|тб|гб/.test(per)) continue; // почасовые, посуточные и за трафик не сравниваем
      if (per === "год") n /= 12;
      if (per === "квартал" || per === "3 мес") n /= 3;
      const usd = Math.round(n * RATES[cur] * 100) / 100;
      if (usd < 0.5) continue; // копеечные допы и промо «10 ₽ за первый месяц»
      if (!best || usd < best.usd) best = { usd, exact: cur === "$", cur };
    }
    }
  }
  return best;
}

const band = (usd) => (usd == null ? 0 : PRICE_STEPS.findIndex((s) => usd <= s) + 1 || PRICE_STEPS.length + 1);

// Минимальная комиссия приёма в процентах из строк вида «СБП 3%, карты 6%»
const FEE_SKIP = /(вывод|конвертац|курс|потери|выпуск|пополнени|холд|верификац)/i;
// шутки из чата и ставки чужих сервисов, упомянутых в карточке
const FEE_SKIP_LINE = /(троллинг|шуточн|\b[a-z0-9-]+\.(?:io|com|ru|net)\b)/i;
export function minFeePct(fees) {
  let best = null;
  for (const f of alive(fees)) {
    if (FEE_SKIP_LINE.test(f.text ?? "")) continue;
    for (const part of (f.text ?? "").split(/;|,\s+|(?<=\d%)\s*\//)) {
      if (FEE_SKIP.test(part)) continue;
      for (const m of part.matchAll(/(\d+(?:[.,]\d+)?)\s?%/g)) {
        const n = parseFloat(m[1].replace(",", "."));
        if (n <= 0 || n >= 30) continue; // 0% у одного мерчанта и шутки про 55% — не ставка
        if (best == null || n < best) best = n;
      }
    }
  }
  return best;
}

const FEE_STEPS = [3, 5, 8];
const feeBand = (p) => (p == null ? 0 : FEE_STEPS.findIndex((s) => p <= s) + 1 || FEE_STEPS.length + 1);

// Порядковые номера для CSS-сортировки (order:): одинаковые значения сохраняют алфавит
function ranks(items, key, dir = 1) {
  const sorted = [...items].sort((a, b) => {
    const ka = key(a), kb = key(b);
    if (ka == null && kb == null) return a.name.localeCompare(b.name, "ru");
    if (ka == null) return 1;
    if (kb == null) return -1;
    return (ka - kb) * dir || a.name.localeCompare(b.name, "ru");
  });
  return new Map(sorted.map((x, i) => [x.id, i + 1]));
}

const verified = (x) => x.data !== "thin" && (x.review?.fresh ?? "ok") === "ok";

function hosters() {
  const raw = load("hosters");
  const lost = [...new Set(raw.flatMap((h) => h.countries ?? []).filter((c) => !regionOf[c]))];
  if (lost.length) console.warn(`build-catalog: страны без региона (попадут в «Другие»): ${lost.join(", ")} — добавь их в REGIONS`);
  const list = raw.map((h) => {
    const price = minMonthly(h.prices);
    const regions = [...new Set((h.countries ?? []).map((c) => regionOf[c] ?? "other"))];
    return { ...h, price, regions, fresh: dateKey(h.ru_access?.date) || dateKey(h.review?.checked) };
  });
  const byPrice = ranks(list, (h) => h.price?.usd);
  const byFresh = ranks(list, (h) => h.fresh || null, -1);
  return Object.fromEntries(
    list.map((h) => [h.id, {
      regions: h.regions,
      price_usd: h.price?.usd ?? null,
      price_exact: h.price?.exact ?? false,
      price_band: band(h.price?.usd),
      verified: verified(h),
      o_price: byPrice.get(h.id),
      o_fresh: byFresh.get(h.id),
    }]),
  );
}

function payments() {
  const list = load("payments").map((p) => ({ ...p, fee: minFeePct(p.fees), fresh: dateKey(p.status?.date) || dateKey(p.review?.checked) }));
  const byFee = ranks(list, (p) => p.fee);
  const byFresh = ranks(list, (p) => p.fresh || null, -1);
  return Object.fromEntries(
    list.map((p) => [p.id, {
      fee: p.fee,
      fee_band: feeBand(p.fee),
      recurring: p.recurring?.state === "yes",
      bot: p.bedolaga?.state === "yes",
      verified: verified(p),
      o_fee: byFee.get(p.id),
      o_fresh: byFresh.get(p.id),
    }]),
  );
}

function protection() {
  const list = load("protection").map((z) => ({ ...z, price: minMonthly(z.prices, { server: false }), fresh: dateKey(z.ru_access?.date) || dateKey(z.review?.checked) }));
  const byPrice = ranks(list, (z) => z.price?.usd);
  const byFresh = ranks(list, (z) => z.fresh || null, -1);
  return Object.fromEntries(
    list.map((z) => [z.id, {
      price_usd: z.price?.usd ?? null,
      price_exact: z.price?.exact ?? false,
      verified: verified(z),
      o_price: byPrice.get(z.id),
      o_fresh: byFresh.get(z.id),
    }]),
  );
}

const catalog = {
  rates: RATES,
  regions: REGIONS.map(([id, name, countries]) => ({ id, name, countries })),
  price_steps: PRICE_STEPS,
  fee_steps: FEE_STEPS,
  hosters: hosters(),
  payments: payments(),
  protection: protection(),
};

mkdirSync(OUT, { recursive: true });
writeFileSync(join(OUT, "catalog.json"), JSON.stringify(catalog));
const n = (o) => Object.keys(o).length;
const priced = Object.values(catalog.hosters).filter((h) => h.price_usd != null).length;
console.log(`build-catalog: хостеров ${n(catalog.hosters)} (с ценой ${priced}), платёжек ${n(catalog.payments)}, защиты ${n(catalog.protection)}`);
