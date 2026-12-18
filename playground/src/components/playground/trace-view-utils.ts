export function getHeaderValue(headers: Record<string, unknown>, name: string): unknown {
  const exactValue = headers[name];
  if (exactValue !== undefined) return exactValue;

  const normalizedName = name.toLowerCase();
  return Object.entries(headers).find(([headerName]) => headerName.toLowerCase() === normalizedName)?.[1];
}

export function hasTraceResponse(headers: string | undefined, response: string | undefined): boolean {
  try {
    const parsedHeaders = JSON.parse(headers || '{}');
    const parsedResponse = JSON.parse(response || '{}');
    return !!getHeaderValue(parsedHeaders, 'X-WG-TRACE') && !!parsedResponse?.extensions?.trace;
  } catch {
    return false;
  }
}
