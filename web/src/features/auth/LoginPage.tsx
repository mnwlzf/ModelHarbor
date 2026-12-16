import { useState } from 'react';
import { useNavigate, useLocation } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Button,
  Card,
  Col,
  ConfigProvider,
  Flex,
  Form,
  Input,
  Layout,
  Row,
  Space,
  Typography,
} from 'antd';
import {
  DeploymentUnitOutlined,
  LockOutlined,
  SafetyCertificateOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';
import { api } from '@/api/endpoints';
import { errorText } from '@/lib/errors';
import { useAuth } from '@/app/auth';
import { useTheme } from '@/app/theme';

interface LoginForm {
  token: string;
}

export default function LoginPage() {
  const { t } = useTranslation('common');
  const { signIn } = useAuth();
  const { tokens } = useTheme();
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
      <Layout.Sider theme="dark" width="42%" breakpoint="lg" collapsedWidth={0} trigger={null}>
        <ConfigProvider
          theme={{
            token: {
              colorText: tokens.sidebarText,
              colorTextSecondary: tokens.sidebarText,
              colorTextHeading: tokens.sidebarText,
            },
          }}
        >
          <Flex vertical justify="center" className="h-full">
            {/* FR-FE-006: the antd grid owns the brand inset; no page-level CSS padding. */}
            <Row>
              <Col span={20} offset={2}>
                <Space direction="vertical" size="large">
                  <Space align="center" size="middle">
                    <Typography.Text>
                      <DeploymentUnitOutlined aria-hidden="true" />
                    </Typography.Text>
                    <Typography.Title level={1} className="mb-0">
                      {t('app.name')}
                    </Typography.Title>
                  </Space>
                  <Typography.Title level={2} className="mb-0">
                    {t('app.tagline')}
                  </Typography.Title>
                  <Typography.Text type="secondary">
                    {t('login.brandDescription')}
                  </Typography.Text>
                  <Space direction="vertical" size="middle">
                    <Flex gap="middle" align="start">
                      <Typography.Text>
                        <ThunderboltOutlined aria-hidden="true" />
                      </Typography.Text>
                      <Typography.Text>{t('login.feature.routing')}</Typography.Text>
                    </Flex>
                    <Flex gap="middle" align="start">
                      <Typography.Text>
                        <SafetyCertificateOutlined aria-hidden="true" />
                      </Typography.Text>
                      <Typography.Text>{t('login.feature.evidence')}</Typography.Text>
                    </Flex>
                    <Flex gap="middle" align="start">
                      <Typography.Text>
                        <LockOutlined aria-hidden="true" />
                      </Typography.Text>
                      <Typography.Text>{t('login.feature.local')}</Typography.Text>
                    </Flex>
                  </Space>
                </Space>
              </Col>
            </Row>
          </Flex>
        </ConfigProvider>
      </Layout.Sider>
      <Layout.Content>
        <Flex align="center" justify="center" className="min-h-screen p-6 md:p-10">
          <Card className="w-full max-w-md">
            <Flex vertical gap="large">
              <Flex vertical gap="small">
                <Typography.Title level={2} className="mb-0">
                  {t('login.heading')}
                </Typography.Title>
                <Typography.Text type="secondary">{t('login.subheading')}</Typography.Text>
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
      </Layout.Content>
    </Layout>
  );
}
