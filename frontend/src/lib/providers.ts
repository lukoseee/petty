import type { ProviderName } from '../api/client'

/** Display names of the providers; the API only has their ids. */
export const providerLabels: Record<ProviderName, string> = {
  gdrive: 'Google Drive',
  dropbox: 'Dropbox',
  box: 'Box',
  onedrive: 'OneDrive',
}

/** The providers Petty offers, in display order. */
export const providerOrder: ProviderName[] = ['gdrive', 'dropbox', 'box', 'onedrive']

/** Chart colours, one clear hue per provider. */
export const providerColors: Record<ProviderName, string> = {
  gdrive: '#F2C14E',
  dropbox: '#5B9BF8',
  box: '#3FCFA0',
  onedrive: '#B48CF5',
}

/**
 * The chart colour of an account: its provider's, faded for a second (third,
 * ...) account of the same provider so they stay apart.
 */
export function accountColor(provider: ProviderName, nth: number): string {
  const alpha = [1, 0.62, 0.38][nth % 3]!
  return alpha === 1 ? providerColors[provider] : `color-mix(in srgb, ${providerColors[provider]} ${alpha * 100}%, #11212D)`
}
