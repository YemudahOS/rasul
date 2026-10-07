export class APIError extends Error {
  status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

export async function api(path: string, init: RequestInit = {}) {
  let response: Response
  try {
    response = await fetch(`/api/v1/${path}`, {
      ...init,
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', ...init.headers },
    })
  } catch {
    throw new APIError('Cannot connect to Rasul. Start the Go control server and check your dashboard connection.', 0)
  }

  const contentType = response.headers.get('Content-Type') ?? ''
  if (contentType.includes('text/html')) {
    throw new APIError('The dashboard received an HTML page instead of a Rasul API response. Check that the Go control server is running and that Vite’s API proxy points to its port. Another web server may be answering this request.', response.status)
  }
  if (!response.ok) {
    const message = await response.text()
    if (response.status === 404) {
      throw new APIError(`Rasul endpoint /api/v1/${path} was not found. Restart the current Go control server and check the API proxy address.`, 404)
    }
    throw new APIError(response.status === 401 && path !== 'login'
      ? 'Your session has expired. Please sign in again.'
      : message.trim() || `Request failed (${response.status}).`, response.status)
  }
  return response
}
