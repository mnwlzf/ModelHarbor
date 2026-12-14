import { useState } from 'react';
import { useNavigate, useLocation } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Flex, Form, Input, Layout, Typography } from 'antd';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { useAuth } from '@/app/auth';

interface LoginForm {
  token: string;
}

export default function LoginPage() {
  const { t } = useTranslation('common');
  const { signIn } = useAuth();
  const navigate = useNavigate();
  const location = useLocation();
  const [error, setError] = useState<string | null>(null);
  const [pending, setPending] = useState(false);

  const submit = async (values: LoginForm) => {
    setError(null);
    setPending(true);
    try {
      await api.validateAdminToken(values.token);
      signIn(values.token);
      const state = location.state as { from?: string } | null;
      const from = state?.from && state.from !== '/login' ? state.from : '/';
      navigate(from, { replace: true });
    } catch (cause) {
      setError(errorText(cause));
    } finally {
      setPending(false);
    }
  };

  return (
    <Layout className="min-h-screen">
      <Flex align="center" justify="center" className="min-h-screen p-4">
        <Card className="w-full max-w-md">
          <Flex vertical gap="large">
            <Flex vertical gap="small">
              <Typography.Title level={2} className="mb-0">
                {t('app.name')}
              </Typography.Title>
              <Typography.Text type="secondary">{t('app.tagline')}</Typography.Text>
              <Flex vertical gap="small">
                <Typography.Title level={3} className="mb-0">
                  {t('login.heading')}
                </Typography.Title>
                <Typography.Text type="secondary">{t('login.subheading')}</Typography.Text>
              </Flex>
            </Flex>

            {error ? <Alert type="error" showIcon message={error} /> : null}

            <Form<LoginForm> layout="vertical" requiredMark={false} onFinish={submit}>
              <Form.Item
                label={t('login.tokenLabel')}
                name="token"
                rules={[{ required: true, message: t('login.required') }]}
              >
                <Input.Password
                  autoFocus
                  autoComplete="current-password"
                  placeholder={t('login.tokenPlaceholder')}
                />
              </Form.Item>
              <Form.Item className="mb-0">
                <Button type="primary" htmlType="submit" block loading={pending}>
                  {t('login.submit')}
                </Button>
              </Form.Item>
            </Form>

            <Alert type="info" showIcon message={t('login.securityHint')} />
          </Flex>
        </Card>
      </Flex>
    </Layout>
  );
}
