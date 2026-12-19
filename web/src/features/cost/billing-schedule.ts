export const BILLING_SCHEDULE_PATH = '/api/v1/admin/billing/schedule';

export const BILLING_SCHEDULE_FIELDS = [
  { name: 'firstReadDelaySeconds', min: 0, max: 86400 },
  { name: 'pageIntervalSeconds', min: 1, max: 86400 },
  { name: 'jitterSeconds', min: 1, max: 3600 },
  { name: 'roundIntervalSeconds', min: 1, max: 86400 },
  { name: 'accountBudgetPerHour', min: 1, max: 3600 },
  { name: 'originBudgetPerHour', min: 1, max: 3600 },
] as const;

export type BillingSchedule = Record<(typeof BILLING_SCHEDULE_FIELDS)[number]['name'], number>;

// The endpoint returns the schedule directly. Fail closed on missing or invalid values.
export function parseBillingSchedule(body: unknown): BillingSchedule {
  if (!body || typeof body !== 'object') throw new Error('Invalid billing schedule');
  const schedule = {} as BillingSchedule;
  for (const { name, min, max } of BILLING_SCHEDULE_FIELDS) {
    const value = (body as Record<string, unknown>)[name];
    if (typeof value !== 'number' || !Number.isInteger(value) || value < min || value > max) {
      throw new Error('Invalid billing schedule');
    }
    schedule[name] = value;
  }
  return schedule;
}
