import i18n from 'i18next';
import { initReactI18next } from 'react-i18next';
import dayjs from 'dayjs';
import 'dayjs/locale/zh-cn';

export const LANGUAGES = ['zh-CN', 'en-US', 'pseudo'] as const;
export type AppLanguage = (typeof LANGUAGES)[number];
export const DEFAULT_LANGUAGE: AppLanguage = 'zh-CN';
const STORAGE_KEY = 'mh.language';

type Json = string | number | boolean | null | Json[] | { [key: string]: Json };
type Resource = { [key: string]: Json };

const modules = import.meta.glob('../locales/*/*.json', { eager: true }) as Record<
  string,
  { default: Resource }
>;

const resources: Record<string, Record<string, Resource>> = {};

for (const [path, module] of Object.entries(modules)) {
  const match = path.match(/^\.\.\/locales\/([^/]+)\/([^/]+)\.json$/);
  if (!match) continue;
  const [, language, namespace] = match;
  if (!resources[language]) resources[language] = {};
  resources[language][namespace] = module.default;
}

function pseudoize(value: Json): Json {
  if (typeof value === 'string') {
    const padding = '·'.repeat(Math.max(0, Math.ceil([...value].length * 0.3)));
    return `⟦⟦${value}${padding}⟧⟧`;
  }
  if (Array.isArray(value)) return value.map(pseudoize);
  if (value && typeof value === 'object') {
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, pseudoize(item)]));
  }
  return value;
}

if (resources['zh-CN']) {
  resources.pseudo = Object.fromEntries(
    Object.entries(resources['zh-CN']).map(([namespace, dictionary]) => [
      namespace,
      pseudoize(dictionary) as Resource,
    ]),
  );
}

export function isSupportedLanguage(value: string | null | undefined): value is AppLanguage {
  return !!value && (LANGUAGES as readonly string[]).includes(value);
}

export function detectLanguage(): AppLanguage {
  if (typeof window !== 'undefined') {
    const fromUrl = new URLSearchParams(window.location.search).get('lang');
    if (isSupportedLanguage(fromUrl)) return fromUrl;
    const stored = window.localStorage.getItem(STORAGE_KEY);
    if (isSupportedLanguage(stored)) return stored;
    const browser = window.navigator.languages?.[0] ?? window.navigator.language ?? '';
    if (browser.toLowerCase().startsWith('en')) return 'en-US';
  }
  return DEFAULT_LANGUAGE;
}

export function htmlLanguage(language: AppLanguage): string {
  if (language === 'pseudo') return 'zh-CN-x-pseudo';
  return language;
}

export function applyDocumentLanguage(language: AppLanguage): void {
  document.documentElement.lang = htmlLanguage(language);
  dayjs.locale(language === 'en-US' ? 'en' : 'zh-cn');
}

export async function initI18n(): Promise<void> {
  const language = detectLanguage();
  const namespaces = Object.keys(resources['zh-CN'] ?? {});
  await i18n.use(initReactI18next).init({
    resources,
    lng: language,
    fallbackLng: DEFAULT_LANGUAGE,
    ns: namespaces,
    defaultNS: 'common',
    fallbackNS: 'common',
    supportedLngs: [...LANGUAGES],
    returnNull: false,
    interpolation: { escapeValue: false },
    // FR-I18N-008: development never hides a missing key behind an empty string.
    parseMissingKeyHandler: (key: string) => (import.meta.env.DEV ? `⟨${key}⟩` : key),
    missingKeyHandler: (_languages, _namespace, key) => {
      if (import.meta.env.DEV) console.error('i18n.missing', key);
    },
    react: { useSuspense: false },
  });
  applyDocumentLanguage(language);
}

export async function changeAppLanguage(language: AppLanguage): Promise<void> {
  window.localStorage.setItem(STORAGE_KEY, language);
  const url = new URL(window.location.href);
  url.searchParams.set('lang', language);
  window.history.replaceState(window.history.state, '', url);
  applyDocumentLanguage(language);
  await i18n.changeLanguage(language);
}

export default i18n;
