/** One `/ui/doc/<key>` href: each segment encoded, since the route splits on
 * `/` and decodes each segment. */
export function docHref(key: string): string {
  return `/ui/doc/${key.split("/").map(encodeURIComponent).join("/")}`;
}
