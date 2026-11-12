const fullFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

export function fullDate(iso: string): string {
  return fullFmt.format(new Date(iso))
}
