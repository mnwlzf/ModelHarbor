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
