// Shared page-level shapes for the runtime feature.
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

// FR-UI-019: conversion probe counts on the runtime overview. A missing field stays null
// (rendered as "—"), and the whole block is hidden when overview.conversion is absent.
export type ConversionCountField = 'total' | 'passed' | 'pending' | 'failed' | 'retry';

export interface ConversionCountCell {
  field: ConversionCountField;
  count: number | null;
}
