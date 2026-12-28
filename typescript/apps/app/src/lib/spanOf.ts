const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

// spanOf is a time in words, rounded up. daysFrom is from how long on it is
// in days.
export function spanOf(ms: number, daysFrom = DAY): string {
  const [unit, name] =
    ms > daysFrom
      ? [DAY, "day"]
      : ms > HOUR
        ? [HOUR, "hour"]
        : [MINUTE, "minute"];
  const count = Math.max(1, Math.ceil(ms / unit));
  return `${count} ${name}${count === 1 ? "" : "s"}`;
}
