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
