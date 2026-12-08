// Аналитика PostHog.
// 1. Браузер: /a.js (собирает Hugo) грузит PostHog, а все его запросы идут через /ph/* на нашем домене —
//    так счётчик не режут блокировщики и не теряются посетители, у которых до posthog.com не достучаться.
// 2. Сервер: события, которых в браузере не бывает, — вызовы MCP и запросы к API из curl и скриптов.
//    Пользователя не идентифицируем: distinct_id — хеш IP + User-Agent + дня, профили не создаются,
//    вместо IP в PostHog уходит только страна от Cloudflare.
const DEFAULT_HOST = "https://eu.i.posthog.com";

export type Track = (event: string, props?: Record<string, unknown>) => void;

const on = (env: Env) => Boolean((env as any).POSTHOG_KEY);
const apiHost = (env: Env) => String((env as any).POSTHOG_HOST || DEFAULT_HOST).replace(/\/$/, "");
const assetsHost = (env: Env) => apiHost(env).replace(".i.posthog.com", "-assets.i.posthog.com");

async function anonId(req: Request) {
  const day = new Date().toISOString().slice(0, 10);
  const raw = `${req.headers.get("cf-connecting-ip") ?? ""}|${req.headers.get("user-agent") ?? ""}|${day}`;
  const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(raw));
  return "anon-" + [...new Uint8Array(buf).slice(0, 10)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

export function tracker(env: Env, req: Request, ctx: ExecutionContext): Track {
  if (!on(env)) return () => {};
  const cf = (req.cf ?? {}) as Record<string, any>;
  const ua = req.headers.get("user-agent") ?? "";
  return (event, props = {}) => {
    ctx.waitUntil(
      (async () => {
        const body = {
          api_key: (env as any).POSTHOG_KEY,
          event,
          distinct_id: await anonId(req),
          properties: {
            ...props,
            $process_person_profile: false,
            $geoip_disable: true,
            $lib: "host.pink-worker",
            $current_url: req.url,
            country: cf.country ?? null,
            asn: cf.asn ?? null,
            user_agent: ua.slice(0, 200),
          },
        };
        await fetch(`${apiHost(env)}/i/v0/e/`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });
      })().catch(() => {}),
    );
  };
}

// Прокси /ph/* → PostHog. Статика (array.js и расширения) кешируется на эдже, события идут как есть.
export async function posthogProxy(env: Env, req: Request, path: string): Promise<Response> {
  if (!on(env)) return new Response(null, { status: 404 });
  const url = new URL(req.url);
  const rest = path.slice(3); // без "/ph"
  const isStatic = rest.startsWith("/static/");
  const target = new URL(rest + url.search, isStatic ? assetsHost(env) : apiHost(env));
  const headers = new Headers();
  for (const k of ["content-type", "content-encoding", "user-agent", "accept", "accept-language", "origin", "referer"]) {
    const v = req.headers.get(k);
    if (v) headers.set(k, v);
  }
  // PostHog определяет страну по IP: передаём адрес посетителя, а не эджа Cloudflare
  const ip = req.headers.get("cf-connecting-ip");
  if (ip) headers.set("x-forwarded-for", ip);
  const res = await fetch(target, {
    method: req.method,
    headers,
    body: req.method === "GET" || req.method === "HEAD" ? undefined : req.body,
    ...(isStatic ? { cf: { cacheTtl: 3600, cacheEverything: true } } : {}),
  });
  const out = new Headers(res.headers);
  out.delete("set-cookie");
  if (isStatic) out.set("cache-control", "public, max-age=3600");
  return new Response(res.body, { status: res.status, headers: out });
}

// Грубая тема запроса для событий API: без самих IP и доменов, только что за тулза
export function endpointOf(path: string): string {
  const m = path.match(/^\/(dns|ping|check|calc|search|ask|ip|help|bench|b|tui|plugins\.json)(?:\/|$)/);
  if (m) return m[1];
  if (path === "/") return "home";
  if (/^\/AS\d+/i.test(path.slice(1).replace(/^\//, "")) || /^\/as\d+/i.test(path)) return "asn";
  if (/^\/[\d.:a-f]+\/\d+\/?$/i.test(path)) return "prefix";
  if (/^\/[\d.]+\/?$/.test(path) || /^\/[0-9a-f:]+\/?$/i.test(path)) return "ip";
  return "host";
}
