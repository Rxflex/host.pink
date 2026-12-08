// Свободные рекламные места на страницах тулз: тематический слот «здесь может быть ваша реклама», ведёт на прайс /reklama/
import ads from "../../data/adslots.json";
import { h } from "./util";

type SlotId = keyof typeof ads.slots;

export function adSlot(slot: SlotId = "general"): string {
  const s = ads.slots[slot] ?? ads.slots.general;
  return `<aside class="adslot adslot-wide" aria-label="Свободное рекламное место"><a href="/reklama/#site-tools">` +
    `<span class="adslot-k">Здесь может быть ваша реклама</span><span class="adslot-t">${h(s.title)}</span>` +
    `<span class="adslot-p">${h(s.pitch)}</span><span class="adslot-w">${h(s.who)}</span>` +
    `<span class="adslot-c">Цены и условия →</span></a></aside>`;
}

export const adContact = ads.contact;
export type { SlotId };
