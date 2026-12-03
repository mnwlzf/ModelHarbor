import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({plugins:[react()],server:{port:15173,strictPort:true,proxy:{'/api':'http://127.0.0.1:18080','/healthz':'http://127.0.0.1:18080'}},build:{outDir:'dist',emptyOutDir:true,rollupOptions:{output:{manualChunks:{'react-vendor':['react','react-dom','react-router-dom'],'antd-vendor':['antd','@ant-design/icons'],'query-vendor':['@tanstack/react-query']}}}}});
