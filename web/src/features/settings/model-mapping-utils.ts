// FR-POOL-036/037: form helpers for model name mappings and the cache keys a write invalidates.
// Pure logic only so it can be unit-tested under node --test.

export interface ModelMappingFormValues {
  alias: string;
  target: string;
}

export interface ModelMappingPayload {
  alias: string;
  target: string;
}

// Mapping names are trimmed before validation and submit; the backend lowercases both sides.
export function trimMappingName(raw: string | null | undefined): string {
  return (raw ?? '').trim();
}

// A name that is empty after trimming is invalid; whitespace-only input never reaches the API.
export function isBlankMappingName(raw: string | null | undefined): boolean {
  return trimMappingName(raw).length === 0;
}

export function modelMappingPayload(values: ModelMappingFormValues): ModelMappingPayload {
  return {
    alias: trimMappingName(values.alias),
    target: trimMappingName(values.target),
  };
}

export const MODEL_MAPPINGS_QUERY_KEY = ['model-mappings'] as const;

// A mapping write merges routes and changes canonical model names, so every surface derived
// from routes, pools, routing previews and the key catalog refetches together.
export const MODEL_MAPPINGS_RELATED_QUERY_KEYS = [
  ['routes'],
  ['model-pools'],
  ['routing'],
  ['keys'],
] as const;

export function mappingInvalidationKeys(): readonly (readonly string[])[] {
  return [MODEL_MAPPINGS_QUERY_KEY, ...MODEL_MAPPINGS_RELATED_QUERY_KEYS];
}
