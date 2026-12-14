import { useLocation, useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Flex, Result } from 'antd';

export default function UnavailablePage() {
  const { t } = useTranslation(['unavailable', 'common']);
  const location = useLocation();
  const navigate = useNavigate();
  const title = location.pathname === '/pricing'
    ? t('pricing.title')
    : location.pathname === '/cache'
      ? t('cache.title')
      : t('cost.title');
  const description = location.pathname === '/pricing'
    ? t('pricing.description')
    : location.pathname === '/cache'
      ? t('cache.description')
      : t('cost.description');

  return (
    <Flex vertical gap="middle">
      <Result
        status="info"
        title={title}
        subTitle={description}
        extra={
          <Button type="primary" onClick={() => navigate('/requests')}>
            {t('common:nav.requests')}
          </Button>
        }
      />
      <Alert type="warning" showIcon message={t('common:state.unavailableDescription')} />
    </Flex>
  );
}
