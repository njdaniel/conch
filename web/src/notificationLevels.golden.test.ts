// Checks the browser's channel notification rule against the golden table of
// the shared rule, pkg/schema/testdata/rules/notification-levels.json (issue
// #1831). Go's schema.ChannelNotificationAlerts is tested against the same
// file (pkg/schema/notification_channel_test.go), so the browser, the pending
// feed and the push sender mean one thing by "this message alerts".
import { describe, expect, it } from 'vitest';
import { channelAlerts } from './notificationLevels';
import type { ChannelNotificationsV1, NotificationKind, NotificationLevel, NotificationPolicy } from './schema/generated';

interface Row {
  readonly policy: NotificationPolicy;
  readonly legacy_muted: boolean;
  readonly level: NotificationLevel;
  readonly muted: boolean;
  readonly muted_until?: string;
  readonly at: string;
  readonly kind: NotificationKind;
  readonly want: boolean;
}

// Read by relative path, so the test sees the table of this checkout.
const tables = import.meta.glob<unknown>('../../pkg/schema/testdata/rules/notification-levels.json', {
  eager: true,
  import: 'default',
});

const policies: readonly string[] = ['off', 'mentions', 'all'];
const levels: readonly string[] = ['default', 'off', 'mentions', 'all'];
const kinds: readonly string[] = ['message', 'mention', 'whisper'];

function isRow(value: unknown): value is Row {
  if (typeof value !== 'object' || value === null) return false;
  const row = value as Record<string, unknown>;
  const keys = Object.keys(row).length;
  return (
    (keys === 7 || (keys === 8 && typeof row.muted_until === 'string')) &&
    typeof row.policy === 'string' && policies.includes(row.policy) &&
    typeof row.legacy_muted === 'boolean' &&
    typeof row.level === 'string' && levels.includes(row.level) &&
    typeof row.muted === 'boolean' &&
    typeof row.at === 'string' &&
    typeof row.kind === 'string' && kinds.includes(row.kind) &&
    typeof row.want === 'boolean'
  );
}

function rows(): readonly Row[] {
  const [table] = Object.values(tables);
  if (!Array.isArray(table)) throw new Error('the notification-levels table was not found, or is not a list');
  const list: readonly unknown[] = table;
  return list.map((row, i) => {
    if (!isRow(row)) throw new Error(`row ${String(i)} of the notification-levels table is not a row`);
    return row;
  });
}

describe('channelAlerts() and the golden table of the shared rule', () => {
  const table = rows();

  it('has the rows the rule needs', () => {
    expect(table.length).toBeGreaterThanOrEqual(360);
    expect(table.some((row) => row.want)).toBe(true);
    expect(table.some((row) => !row.want)).toBe(true);
    expect(table.some((row) => row.muted_until !== undefined && row.muted_until === row.at)).toBe(true);
  });

  it.each(table.map((row, i) => ({ i, row, title: JSON.stringify(row) })))('row $i: $title', ({ row }) => {
    const channel: ChannelNotificationsV1 = {
      channel_id: 1,
      level: row.level,
      muted: row.muted,
      ...(row.muted_until === undefined ? {} : { muted_until: row.muted_until }),
    };
    expect(channelAlerts(row.policy, row.legacy_muted, channel, Date.parse(row.at), row.kind)).toBe(row.want);
  });
});
