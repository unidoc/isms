// The outcome of the access request a visitor sent with a sign-in link, handed
// from the sign-in page to the trust page they land on next. In memory only:
// it is said once, on the very next trust page, and a reload forgets it.
let pending = null

export function setTrustRequestNotice(slug, status) {
  pending = status ? { slug, status } : null
}

// Returns the status once for this organization, then forgets it.
export function takeTrustRequestNotice(slug) {
  if (!pending || pending.slug !== slug) return ''
  const { status } = pending
  pending = null
  return status
}
