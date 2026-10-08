/**
 * A fetch implementation backed by XMLHttpRequest, so uploads can report
 * progress (fetch cannot). Used as the per-request `fetch` of the generated
 * openapi-fetch client: the typed client still builds the URL and parses the
 * response; only the transport changes. `body` is sent instead of the
 * Request's own body so large files are streamed, not buffered.
 */
export function xhrFetch(body: XMLHttpRequestBodyInit, onProgress: (loaded: number, total: number) => void) {
  return (request: Request): Promise<Response> =>
    new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest()
      xhr.open(request.method, request.url)
      xhr.withCredentials = true
      request.headers.forEach((value, key) => {
        // The browser sets the multipart boundary itself.
        if (key.toLowerCase() !== 'content-type') xhr.setRequestHeader(key, value)
      })
      xhr.responseType = 'blob'
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable) onProgress(e.loaded, e.total)
      }
      xhr.onload = () => {
        const headers = new Headers()
        for (const line of xhr.getAllResponseHeaders().trim().split(/[\r\n]+/)) {
          const i = line.indexOf(':')
          if (i > 0) headers.append(line.slice(0, i).trim(), line.slice(i + 1).trim())
        }
        resolve(new Response(xhr.status === 204 ? null : (xhr.response as Blob), { status: xhr.status, headers }))
      }
      xhr.onerror = () => reject(new TypeError('Network error during upload'))
      xhr.onabort = () => reject(new DOMException('Upload cancelled', 'AbortError'))
      request.signal.addEventListener('abort', () => xhr.abort())
      xhr.send(body)
    })
}
