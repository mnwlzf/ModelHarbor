import { useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  Divider,
  Flex,
  Form,
  Input,
  Segmented,
  Select,
  Typography,
} from 'antd';
import { CopyOutlined, ImportOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import { useTheme } from '@/app/theme';
import { changeAppLanguage, isSupportedLanguage, LANGUAGES, type AppLanguage } from '@/i18n';

// FR-UI-021~024 / FR-PAL-007/010: theme and language are local-only presentation preferences.
export function AppearanceCard() {
  const { t, i18n } = useTranslation(['settings', 'common']);
  const { message } = App.useApp();
  const {
    mode,
    presetId,
    presets,
    setMode,
    setPreset,
    exportPreset,
    importPreset,
    presetLabel,
  } = useTheme();

  const [importText, setImportText] = useState('');
  const [importErrors, setImportErrors] = useState<string[]>([]);
  const [languagePending, setLanguagePending] = useState(false);
  const [copying, setCopying] = useState(false);

  const resolvedLanguage = i18n.resolvedLanguage ?? i18n.language;
  const currentLanguage: AppLanguage = isSupportedLanguage(resolvedLanguage)
    ? resolvedLanguage
    : 'zh-CN';

  const presetOptions = presets.map((preset) => ({
    value: preset.id,
    label: presetLabel(preset),
  }));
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

  const copyPreset = async () => {
    setCopying(true);
    try {
      await navigator.clipboard.writeText(exportPreset());
      void message.success(t('common:action.copied'));
    } catch {
      void message.error(t('appearance.copyFailed'));
    } finally {
      setCopying(false);
    }
  };

  const importCurrentPreset = () => {
    const errors = importPreset(importText);
    setImportErrors(errors);
    if (errors.length > 0) return;
    setImportText('');
    void message.success(t('appearance.importSuccess'));
  };

  return (
    <Card title={t('appearance.title')}>
      <Flex vertical gap="middle">
        <Typography.Text type="secondary">{t('appearance.description')}</Typography.Text>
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
          <Form.Item label={t('common:theme.preset')} extra={t('appearance.presetHelp')}>
            <Select
              value={presetId}
              options={presetOptions}
              onChange={setPreset}
              aria-label={t('common:theme.preset')}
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

        <Divider />

        <Flex vertical gap="small">
          <Typography.Title level={5}>{t('appearance.exportTitle')}</Typography.Title>
          <Typography.Text type="secondary">{t('appearance.exportDescription')}</Typography.Text>
          <Input.TextArea
            readOnly
            value={exportPreset()}
            autoSize={{ minRows: 6, maxRows: 12 }}
            aria-label={t('appearance.exportLabel')}
          />
          <Flex>
            <Button
              icon={<CopyOutlined />}
              onClick={() => void copyPreset()}
              loading={copying}
              disabled={copying}
            >
              {t('common:action.copy')}
            </Button>
          </Flex>
        </Flex>

        <Divider />

        <Flex vertical gap="small">
          <Typography.Title level={5}>{t('appearance.importTitle')}</Typography.Title>
          <Typography.Text type="secondary">{t('appearance.importDescription')}</Typography.Text>
          <Input.TextArea
            value={importText}
            onChange={(event) => setImportText(event.target.value)}
            autoSize={{ minRows: 6, maxRows: 12 }}
            placeholder={t('appearance.importPlaceholder')}
            aria-label={t('appearance.importLabel')}
          />
          <Flex wrap gap="small" align="center">
            <Button
              icon={<ImportOutlined />}
              onClick={importCurrentPreset}
              disabled={importText.trim().length === 0}
            >
              {t('appearance.importButton')}
            </Button>
            <Typography.Text type="secondary">{t('appearance.importLocalOnly')}</Typography.Text>
          </Flex>
          {importErrors.length > 0 ? (
            <Alert
              type="error"
              showIcon
              message={t('appearance.importErrorsTitle')}
              description={
                <Flex vertical gap="small">
                  <Typography.Text>{t('appearance.importErrorsDescription')}</Typography.Text>
                  <Typography.Text strong>{t('appearance.importErrorsTechnical')}</Typography.Text>
                  <ul>
                    {importErrors.map((error, index) => (
                      <li key={`${index}-${error}`}>
                        <Typography.Text code>{error}</Typography.Text>
                      </li>
                    ))}
                  </ul>
                </Flex>
              }
            />
          ) : null}
        </Flex>
      </Flex>
    </Card>
  );
}
