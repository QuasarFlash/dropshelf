// The shapes GET /api/v1/... answers with. They are aliases of schema.d.ts, which openapi-typescript
// generates from api/openapi.yaml, which the server generates from its own route table: so a field
// the server stops sending stops compiling here. Regenerate with `make web-api-types`; `make
// web-api-types-check` fails when the checked-in copy is stale. The comments stay here because this is
// where the dashboard reads them; the shapes are the server's.
import type { components } from './schema'

type Schemas = components['schemas']

export type User = Schemas['User']
/** Me is the caller's own answer: the user, and the limits that apply to them. */
export type Me = Schemas['Me']
export type Owner = Schemas['Owner']
/**
 * Profile is a member as anyone may see them. picture is the identity provider's URL and avatarUrl
 * the uploaded one; the dashboard prefers the second, which is why avatarUrl is null rather than
 * absent when nothing has been uploaded: "absent" and "none uploaded" have to be one answer for that
 * choice to be made in one place.
 */
export type Profile = Schemas['Profile']
/**
 * Social is what a drop says about reactions. likes and comments are everyone's and are the server's
 * to say, because two people can react at once; likedByMe and bookmarkedByMe are about the member who
 * asked. A bookmark appears in nobody else's answer, so this is the only place it is ever seen.
 */
export type Social = Schemas['Social']
/** Comment is one remark on a drop. body is text and nothing here interprets it. */
export type Comment = Schemas['Comment']
export type Reaction = Schemas['Reaction']
/** Anchor is the spot on a drop's page a comment is pinned to, as the pin script wrote it (design 2026-10-24 section 5.2). */
export type Anchor = Schemas['Anchor']
/** Notification is one line of the bell's list (design 2026-10-24 section 3.5). */
export type Notification = Schemas['Notification']
export type NotificationPage = Schemas['NotificationPage']
export type Drop = Schemas['Drop']
export type Deploy = Schemas['Deploy']
export type Visibility = Drop['visibility']
/** Role is what a person added to a drop may do: a viewer opens it, an editor also deploys, publishes, renames and manages its data. */
export type Role = Schemas['Grant']['role']
export type DeployStatus = Deploy['status']
/**
 * Version is one deploy as the drop's history shows it. previewUrl is the server's own address for
 * looking at that version: an address of the version's own, v<n>--<slug> under the base domain,
 * where n is the deploy's version, so that the drop's own address is never put into a preview and
 * always serves the live version. It is absent when the version cannot be previewed, which is
 * purged, pending or failed, and also when no such address can be built. It is never built here,
 * because only the server knows the base domain, which versions still have objects behind them, and
 * whether an address fits. The number in the address is the deploy's own version, which is what the
 * table prints, so the address on screen and the row it sits in name the same thing.
 */
export type Version = Schemas['Version']
/** Person is one address a drop is shared with. user is null until that address has signed in. */
export type Person = Schemas['Grant']
/** Page is the cursor-paged listing every DropPage, CommentPage and the like has the shape of. */
/** total is how many items the listing matches across its pages, where the server counts them (the drop listing does). */
export type Page<T> = { items: T[]; nextCursor?: string; total?: number }
export type SlugAvailability = Schemas['SlugAvailability']
export type DropPatch = Schemas['DropPatch']
/**
 * Token is one entry of the Tokens page. An entry with oauth is a sign-in from an MCP client rather
 * than a token the member made: createdAt is when they approved it, expiresAt is the current access
 * token's, which the client renews by itself, and renewsUntil is when the sign-in ends regardless.
 */
export type Token = Schemas['Token']
export type NewToken = Schemas['NewToken']
export type DeployAccepted = Schemas['DeployAccepted']
export type Problem = Schemas['Problem']
/** OwnerStats is what a member holds now: live drops and the bytes of their current deploys. */
export type OwnerStats = Schemas['OwnerStats']
/** AdminUser is a member as the admin users listing shows them. disabledAt is null while active. */
export type AdminUser = Schemas['AdminUser']
/** Settings is the redacted configuration as YAML, the build, and the reaper's last run on the replica that answered. */
export type Settings = Schemas['Settings']
/**
 * AdminDropFilters are the admin drops listing's query parameters, in the configuration's vocabulary
 * (expiring=7d, larger=100MB). owner is a user id. An empty or absent value is no filter.
 */
export type AdminDropFilters = { state?: Drop['state']; expiring?: string; larger?: string; owner?: string; q?: string }
/**
 * Instance is what the dashboard needs to know about the server before it renders anything: the drop
 * types createDrop accepts, the retention and upload limits, and which platform APIs the drop hosts
 * serve. The social and profile caps are the ones the routes enforce, read from the same
 * configuration, so a form can refuse what the server would refuse before anyone waits for the
 * refusal; both are in bytes, not characters. An off platform capability is reported as off, never
 * omitted, and its limits are present only when it is on.
 */
export type Instance = Schemas['Instance']

/**
 * The three shape checks the deploy flow depends on. They exist because an answer that parses as JSON
 * is not yet an answer this flow can follow: a body of `{}` from an accepted upload used to resolve,
 * and the flow then read `status` off nothing and reported the type error as a deploy that failed,
 * which is a claim about the server made out of an answer nobody could read. Every other reader of
 * this API is a query whose failure is one message on one screen; these three answers are the ones
 * the flow steers by, so they are the three that are checked.
 *
 * Each checks what the flow steers by and nothing else, because a check stricter than the dependency
 * would throw away an acceptance over a field this dashboard only prints. So the deploy's id, which
 * is the poll's address, and its status, which the flow branches on, are required, and the drop has
 * to be there to be carried, but its own fields are not: a drop with no address is one blank link on
 * one card, where discarding the id of a deploy the server has accepted would leave a live deploy
 * nobody can follow.
 *
 * `status` is checked for being a non-empty string rather than for being one of the four above, on
 * purpose: a status this dashboard has never heard of is still the server saying something about the
 * deploy, and the flow deliberately ends on it rather than polling for a pending it will never see.
 * A missing status is not that.
 *
 * `isDrop` is the same rule applied to the one drop answer a decision is read off, the lookup the
 * unconfirmed card reports. Its dependency is the owner's id, which is what says whether the drop of
 * that name is the reader's, and it is the one read there that can throw: everything else on a drop
 * is printed. So an owner with an id is required and nothing else is, and a body that has neither
 * becomes a lookup this browser could not read rather than a type error shown to the reader as the
 * reason a name could not be checked.
 */
function present(v: unknown): v is string {
  return typeof v === 'string' && v !== ''
}

function fields(v: unknown): Record<string, unknown> | null {
  return typeof v === 'object' && v !== null ? (v as Record<string, unknown>) : null
}

export function isDeploy(v: unknown): v is Deploy {
  const d = fields(v)
  return d !== null && present(d.id) && present(d.status)
}

export function isDeployAccepted(v: unknown): v is DeployAccepted {
  const a = fields(v)
  return a !== null && isDeploy(a.deploy) && fields(a.drop) !== null
}

export function isDrop(v: unknown): v is Drop {
  const s = fields(v)
  if (s === null) return false
  const owner = fields(s.owner)
  return owner !== null && present(owner.id)
}

/** A drop database's usage, for the Data card: totals, the limits with the drop's own byte cap, and a row per collection. */
export type CollectionStat = Schemas['CollectionStat']
export type DropDB = Schemas['DropDB']
/** An asset a drop's visitor uploaded, as the Assets panel lists it; url is the path on the drop's address. */
export type DropAsset = Schemas['DropAsset']
export type DropAssetsPage = Schemas['DropAssetPage']

// Connectors (design 2026-10-26 and its grants addendum). A source is a connection with its limits;
// grants on it say who may use it, what each may read and how their queries are approved.
export type ConnectorSource = Schemas['ConnectorSource']
export type ConnectorSourceInput = Schemas['ConnectorSourceInput']
export type SourceGrant = Schemas['SourceGrant']
export type ScopeEntry = Schemas['ScopeEntry']
export type GrantRef = Schemas['GrantRef']
export type Impact = Schemas['Impact']
export type SourceUsage = Schemas['SourceUsage']
export type ConnectorTest = Schemas['ConnectorTest']
export type CatalogRelation = Schemas['CatalogRelation']
export type QueryApproval = Schemas['QueryApproval']
export type QueryStats = Schemas['QueryStats']
export type DropQuery = Schemas['DropQuery']
export type CollectionRead = Schemas['CollectionRead']
export type QueryStateName = QueryApproval['state']
/** SourceSaved is a source write's answer: the source, and what its grant change did. */
export type SourceSaved = ConnectorSource & { impact: Impact | null; recheckError?: string }
/** QueryFilters are the Queries tab's filters, as the address and the API carry them. */
export type QueryFilters = { state?: QueryStateName; source?: string; under?: string; drop?: string }
/** Connection is one MCP server as a member sees it: whether they are connected, and how they sign in. */
export type Connection = Schemas['Connection']
/** SourceTool is one tool an MCP server offers, with what it says about itself. */
export type SourceTool = Schemas['SourceTool']
/** SourceMember is one member connected to an MCP server, as its Members tab lists them. */
export type SourceMember = Schemas['SourceMember']
/** DropAccess is the servers a drop's calls sign the member asking in to. */
export type DropAccess = Schemas['DropAccess']
