import test from 'node:test';
import assert from 'node:assert/strict';
import { parseBillingSchedule } from '../src/features/cost/billing-schedule.ts';

const minimum = {
  firstReadDelaySeconds: 0,
  pageIntervalSeconds: 1,
  jitterSeconds: 1,
  roundIntervalSeconds: 1,
  accountBudgetPerHour: 1,
  originBudgetPerHour: 1,
};

const maximum = {
  firstReadDelaySeconds: 86400,
  pageIntervalSeconds: 86400,
  jitterSeconds: 3600,
  roundIntervalSeconds: 86400,
  accountBudgetPerHour: 3600,
  originBudgetPerHour: 3600,
};

test('billing schedule accepts a direct six-field response and keeps first read delay zero', () => {
  assert.deepEqual(parseBillingSchedule({ ...minimum, unrelated: 'ignored' }), minimum);
  assert.deepEqual(parseBillingSchedule(maximum), maximum);
  assert.throws(() => parseBillingSchedule({ data: minimum }));
});

test('billing schedule rejects missing, non-integer and out-of-range values for each field', () => {
  for (const field of Object.keys(minimum) as (keyof typeof minimum)[]) {
    for (const value of [undefined, null, '1', 1.5, minimum[field] - 1, maximum[field] + 1]) {
      assert.throws(() => parseBillingSchedule({ ...minimum, [field]: value }), `${field}: ${value}`);
    }
  }
});
