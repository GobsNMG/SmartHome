import { useEffect, useState } from "react";

// The hub's own 800x480 screen: the same query as the kiosk rules of
// smart-home.css. Each view fits it whole, so nothing there needs scrolling;
// lists that cannot fit are turned page by page (Pager in parts.tsx).
const KIOSK = "(min-width: 761px) and (max-height: 620px)";

export function useKiosk() {
  const [match, setMatch] = useState(() => matchMedia(KIOSK).matches);
  useEffect(() => {
    const media = matchMedia(KIOSK);
    const update = () => setMatch(media.matches);
    media.addEventListener("change", update);
    update();
    return () => media.removeEventListener("change", update);
  }, []);
  return match;
}

export interface Pages<T> { shown: T[]; page: number; count: number; turn: (by: number) => void }

/**
 * One page of a list on the kiosk, the whole list elsewhere. A page holds
 * `room` units; an item takes `size(item)` of them (1 unless given).
 */
export function usePages<T>(items: T[], room: number, size: (item: T) => number = () => 1): Pages<T> {
  const kiosk = useKiosk();
  const [at, setAt] = useState(0);
  if (!kiosk) return { shown: items, page: 0, count: 1, turn: () => {} };
  const pages: T[][] = [[]];
  let used = 0;
  for (const item of items) {
    const takes = size(item);
    if (used + takes > room && pages[pages.length - 1].length > 0) {
      pages.push([]);
      used = 0;
    }
    pages[pages.length - 1].push(item);
    used += takes;
  }
  const page = Math.min(at, pages.length - 1);
  return { shown: pages[page], page, count: pages.length, turn: (by) => setAt(Math.max(0, Math.min(pages.length - 1, page + by))) };
}
