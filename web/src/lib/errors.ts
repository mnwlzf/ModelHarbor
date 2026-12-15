import { ApiError } from '@/api/client';
import i18n from '@/i18n';

export function errorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.code === 'network_error') return i18n.t('errors:network_error');
    const key = `errors:${error.code}`;
    if (i18n.exists(key)) return i18n.t(key);
    if (import.meta.env.DEV) console.error('i18n.missing', key);
    return error.message || i18n.t('api.unknownError');
  }
  if (error instanceof Error && error.message) {
    if (import.meta.env.DEV) console.error('i18n.missing_error_object');
    return error.message;
  }
  return i18n.t('api.unknownError');
}

export function requestIdOf(error: unknown): string | null {
  return error instanceof ApiError ? error.requestId : null;
}

// FR-I18N-006: stable server codes (sync lastError, bulk failure reasons, ...) are looked
// up in errors.json; an unknown code stays visible as-is instead of being hidden.
export function codeText(code: string | null | undefined): string {
  if (!code) return '';
  const key = `errors:${code}`;
  if (i18n.exists(key)) return i18n.t(key);
  return code;
}
