import { useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Checkbox, Divider, Flex, Popover, Tooltip, Typography } from 'antd';
import { SettingOutlined } from '@ant-design/icons';
import type { TableColumnsType } from 'antd';
import {
  clearColumnPrefs,
  filterVisibleColumns,
  isLockedColumn,
  needsColumnSettings,
  readColumnPrefs,
  toggleHiddenKey,
  writeColumnPrefs,
} from '@/lib/column-prefs';

// FR-UX-013: tables wider than eight columns expose a "column settings" picker
// whose choice is remembered in this browser (FR-SU-006). Locked columns
// (actions) stay visible so the table never loses its only way to act.

interface ColumnMeta {
  key: string;
  title: string;
  locked: boolean;
}

function browserStorage() {
  return window.localStorage;
}

/** Reads the visible label from a string or a React element tree (Tooltip wrappers included). */
function textOf(value: unknown): string {
  if (typeof value === 'string') return value;
  if (typeof value === 'number') return String(value);
  if (Array.isArray(value)) return value.map(textOf).join('');
  if (value && typeof value === 'object' && 'props' in value) {
    const props = (value as { props?: { children?: unknown } }).props;
    if (props && 'children' in props) return textOf(props.children);
  }
  return '';
}

function columnTitle(column: TableColumnsType<unknown>[number], fallback: string): string {
  const { title } = column as { title?: unknown };
  const text = textOf(title).trim();
  return text || fallback;
}

function columnKeyOf(column: TableColumnsType<unknown>[number]): string | undefined {
  const { key, dataIndex } = column as { key?: unknown; dataIndex?: unknown };
  if (typeof key === 'string') return key;
  if (typeof dataIndex === 'string') return dataIndex;
  return undefined;
}

export function useColumnSettings<T extends object>(
  tableId: string,
  columns: TableColumnsType<T>,
  options?: { alwaysShow?: boolean },
): { columns: TableColumnsType<T>; control: ReactNode } {
  const { t } = useTranslation('common');
  const meta = useMemo<ColumnMeta[]>(() => {
    const items: ColumnMeta[] = [];
    for (const column of columns) {
      const key = columnKeyOf(column as TableColumnsType<unknown>[number]);
      if (!key) continue;
      items.push({
        key,
        title: columnTitle(column as TableColumnsType<unknown>[number], key),
        locked: isLockedColumn(key),
      });
    }
    return items;
  }, [columns]);

  const allKeys = useMemo(() => meta.map((item) => item.key), [meta]);
  const enabled = options?.alwaysShow || needsColumnSettings(allKeys.length);

  const [hiddenKeys, setHiddenKeys] = useState<string[]>(() =>
    enabled ? readColumnPrefs(tableId, allKeys, browserStorage()) : [],
  );

  const toggle = (key: string) => {
    setHiddenKeys((previous) => {
      const next = toggleHiddenKey(previous, key, allKeys);
      writeColumnPrefs(tableId, next, browserStorage());
      return next;
    });
  };

  const reset = () => {
    clearColumnPrefs(tableId, browserStorage());
    setHiddenKeys([]);
  };

  const visibleColumns = useMemo(
    () => (enabled ? filterVisibleColumns(columns, hiddenKeys) : columns),
    [columns, enabled, hiddenKeys],
  );

  const control = enabled ? (
    <Popover
      trigger="click"
      placement="bottomRight"
      title={t('table.columns.title')}
      content={
        <Flex vertical gap="small" className="min-w-48">
          <Typography.Text type="secondary">{t('table.columns.hint')}</Typography.Text>
          <Flex vertical gap={4}>
            {meta.map((item) => (
              <Checkbox
                key={item.key}
                checked={!hiddenKeys.includes(item.key)}
                disabled={item.locked}
                onChange={() => toggle(item.key)}
              >
                {item.title}
              </Checkbox>
            ))}
          </Flex>
          <Divider className="my-0" />
          <Button size="small" onClick={reset} disabled={hiddenKeys.length === 0}>
            {t('table.columns.reset')}
          </Button>
        </Flex>
      }
    >
      <Tooltip title={t('table.columns.tooltip')}>
        <Button size={options?.alwaysShow ? 'middle' : 'small'} icon={<SettingOutlined />}>
          {t('table.columns.action')}
        </Button>
      </Tooltip>
    </Popover>
  ) : null;

  return { columns: visibleColumns, control };
}
