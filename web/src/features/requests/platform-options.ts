// FR-UI-015: request-log model platform filter options.
// Platform is derived on the backend from the canonical public model name; this list
// mirrors domain.KnownModelPlatforms() and only labels those stable ids.

export const REQUEST_PLATFORM_DEFS = [
  { value: 'deepseek' },
  { value: 'kimi' },
  { value: 'gemini' },
  { value: 'openai' },
  { value: 'claude' },
  { value: 'qwen' },
  { value: 'glm' },
  { value: 'grok' },
  { value: 'mistral' },
  { value: 'llama' },
  { value: 'doubao' },
  { value: 'minimax' },
  { value: 'ernie' },
  { value: 'hunyuan' },
  { value: 'step' },
  { value: 'yi' },
  { value: 'baichuan' },
  { value: 'spark' },
  { value: 'other' },
] as const;

export type RequestPlatform = (typeof REQUEST_PLATFORM_DEFS)[number]['value'];

const REQUEST_PLATFORM_VALUES = new Set<string>(REQUEST_PLATFORM_DEFS.map((item) => item.value));

export function isRequestPlatform(value: string): value is RequestPlatform {
  return REQUEST_PLATFORM_VALUES.has(value);
}
