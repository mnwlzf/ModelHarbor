import { useEffect, useRef, useState, type RefObject } from 'react';
import { useTranslation } from 'react-i18next';
import i18n from '@/i18n';
import { DASH } from '@/lib/format';

// Intl formatters must receive a BCP 47 locale; pseudo-localized text still uses the source locale.
export function useFormatLocale(): string {
  const { i18n: instance } = useTranslation(['runtime', 'common']);
  return instance.language === 'pseudo' ? 'zh-CN' : instance.language;
}

// FR-I18N-006: map stable backend error codes to localized text, never to raw upstream messages.
export function errorCodeText(code: string | null | undefined): string {
  if (!code) return DASH;
  const key = `errors:${code}`;
  return i18n.exists(key) ? i18n.t(key) : code;
}

export function parsePositiveInt(raw: string | null | undefined): number | null {
  if (!raw || !/^\d+$/.test(raw)) return null;
  const value = Number(raw);
  return Number.isSafeInteger(value) && value > 0 ? value : null;
}

// FR-UX-019: the table body is the only scroll container of a data page. The available height
// is measured from the flex box that owns the remaining vertical space, minus the sticky
// header, so the summary bar above and the footer below never leave the viewport.
export function useTableBodyHeight(): {
  ref: RefObject<HTMLDivElement | null>;
  height: number;
} {
  const ref = useRef<HTMLDivElement | null>(null);
  const [height, setHeight] = useState(0);

  useEffect(() => {
    const container = ref.current;
    if (!container || typeof ResizeObserver === 'undefined') return;
    const measure = () => {
      const header = container.querySelector('thead');
      const headerHeight = header instanceof HTMLElement ? header.getBoundingClientRect().height : 0;
      const available = container.clientHeight - headerHeight - 2;
      setHeight(available > 0 ? Math.floor(available) : 0);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(container);
    return () => observer.disconnect();
  }, []);

  return { ref, height };
}
