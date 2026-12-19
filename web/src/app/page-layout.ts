// FR-UX-019: routes that render a full-height data page. Their content area starts at the
// first pixel of the render area (no padding, no header divider), the page fills the
// viewport height, and scrolling happens inside the table body only.
//
// The reference implementation of this layout is /requests (web/src/features/requests).
// Pages that are not data pages (overview, settings, login, 404) keep the padded content
// area whose single scroll container is the content element itself.

export const FLUSH_ROUTES: readonly string[] = [
  '/requests',
  '/upstream',
  '/routing',
  '/keys',
  '/cost',
  '/profit',
  '/pricing',
  '/cache',
  '/runtime',
];

/** True when the route (or one of its sub-routes, e.g. /upstream/sites/3) is a data page. */
export function isFlushRoute(pathname: string): boolean {
  return FLUSH_ROUTES.some(
    (route) => pathname === route || pathname.startsWith(`${route}/`),
  );
}
