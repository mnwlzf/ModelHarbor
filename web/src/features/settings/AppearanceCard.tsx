import { useState } from 'react';
import { Alert, App, Flex, Form, Segmented, Select } from 'antd';
import { useTranslation } from 'react-i18next';
import { useTheme } from '@/app/theme';
import { changeAppLanguage, isSupportedLanguage, LANGUAGES, type AppLanguage } from '@/i18n';
import { SettingsCard } from './SettingsCard';

// FR-UI-021~024: theme mode and language are local-only presentation preferences.
// DEC-015: the appearance card only switches light/dark; there is no palette picker.
export function AppearanceCard() {
  const { t, i18n } = useTranslation(['settings', 'common']);
  const { message } = App.useApp();
  const { mode, setMode } = useTheme();

  const [languagePending, setLanguagePending] = useState(false);

  const resolvedLanguage = i18n.resolvedLanguage ?? i18n.language;
  const currentLanguage: AppLanguage = isSupportedLanguage(resolvedLanguage)
    ? resolvedLanguage
    : 'zh-CN';

  const languageOptions = LANGUAGES.map((language) => ({
    value: language,
    label:
      language === 'zh-CN'
        ? t('common:theme.languageZh')
        : language === 'en-US'
          ? t('common:theme.languageEn')
          : t('common:theme.languagePseudo'),
  }));

  const changeLanguage = async (language: string) => {
    setLanguagePending(true);
    try {
      await changeAppLanguage(language as AppLanguage);
    } catch {
      void message.error(t('appearance.languageChangeFailed'));
    } finally {
      setLanguagePending(false);
    }
  };

  return (
    <SettingsCard title={t('appearance.title')} description={t('appearance.description')}>
      <Flex vertical gap="small">
        <Alert
          type="info"
          showIcon
          message={t('appearance.localOnlyTitle')}
          description={t('appearance.localOnlyDescription')}
        />
        <Form layout="vertical">
          <Form.Item label={t('appearance.mode')}>
            <Segmented
              value={mode}
              options={[
                { value: 'light', label: t('common:theme.light') },
                { value: 'dark', label: t('common:theme.dark') },
              ]}
              onChange={(value) => setMode(value === 'dark' ? 'dark' : 'light')}
              aria-label={t('appearance.mode')}
            />
          </Form.Item>
          <Form.Item label={t('common:theme.language')}>
            <Select
              value={currentLanguage}
              options={languageOptions}
              loading={languagePending}
              disabled={languagePending}
              onChange={(value) => void changeLanguage(String(value))}
              aria-label={t('common:theme.language')}
            />
          </Form.Item>
        </Form>
      </Flex>
    </SettingsCard>
  );
}
