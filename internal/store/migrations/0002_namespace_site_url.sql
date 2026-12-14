-- 0002_namespace_site_url.sql
--
-- A namespace needs to know which site its tokens are for.
--
-- Without this, an invite exchanged on outpost-storage.lmorchard.com stored its
-- token in that origin's localStorage, and the shim running on
-- wishlist.lmorchard.com could never read it: localStorage is per-origin. The
-- exchange also redirected to "/", which is a 404 on a service host.
--
-- site_url is the page the giver actually came for. It is both the post-exchange
-- destination and the only origin allowed to hand a token to the browser.
--
-- NULL means "unknown": the exchange falls back to a plain success page rather
-- than redirecting somewhere broken. A namespace created without a site still
-- works for API clients, and the CLI warns that the browser overlay cannot.

ALTER TABLE namespaces ADD COLUMN site_url TEXT;
