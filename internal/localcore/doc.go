// Package localcore holds what the client needs to decide authored rules on
// the developer's machine with no OpenBox service: a copy of core's decider
// (decide), a reader for repo and user rule files (rulefile), the pack source
// built from those files (FileSource), the local acknowledgement store
// (AckStore) and the local verdict (Evaluate). Nothing under it constructs a
// server client or sends anything over the network.
package localcore
