import type { ProviderName } from '../api/client'

/** Display names of the providers; the API only has their ids. */
export const providerLabels: Record<ProviderName, string> = { dropbox: 'Dropbox', onedrive: 'OneDrive', gdrive: 'Google Drive', box: 'Box' }
