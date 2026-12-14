// Shared page-level token option shape for the runtime feature.
// API contracts themselves live in web/src/api/types.ts.

export interface TokenOption {
  value: number;
  label: string;
  name: string;
  enabled: boolean;
  hasKey: boolean;
  siteName: string;
  accountName: string;
}
