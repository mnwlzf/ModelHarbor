import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// 分包用函数而不是对象列表：对象写法下 react-dom 会被分到 antd-vendor，
// 而它的开发版里有一处标识符被压缩器改名后变成未定义（aurrentHook），第二次渲染就崩。
// 这里把 react / react-dom / scheduler 单独放进 react-vendor，压缩后每个包都能独立自检。
const vendor = (id: string) => {
  if (/node_modules[\\/](react|react-dom|scheduler)[\\/]/.test(id)) return 'react-vendor';
  if (/node_modules[\\/](antd|@ant-design|@rc-component|rc-[^\\/]+)[\\/]/.test(id)) return 'antd-vendor';
  if (/node_modules[\\/]@tanstack[\\/]/.test(id)) return 'query-vendor';
  return undefined;
};

export default defineConfig({plugins:[react()],server:{port:15173,strictPort:true,proxy:{'/api':'http://127.0.0.1:18080','/healthz':'http://127.0.0.1:18080'}},build:{outDir:'dist',emptyOutDir:true,rollupOptions:{output:{manualChunks:vendor}}}});
