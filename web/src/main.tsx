import '@ant-design/v5-patch-for-react-19';
import './styles.css';
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import App from './app/App';
import { initI18n } from './i18n';
import { applyBootTheme } from './app/theme';

applyBootTheme();
await initI18n();

const container = document.getElementById('root');
if (!container) throw new Error('ModelHarbor root element is missing');

createRoot(container).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
