+++
title = "Crypto Providers"
chapter = false
weight = 30
pre = "<b>5. </b>"
+++

## Selecting a provider

With Mythic's external crypto-provider API, select
`provider:<service>:<scheme>` in the HTTP or TCP profile's `AESPSK` parameter.
The builder selects the implementation's Go build tag and embeds its scheme
and opaque provider configuration into the profile's compile-time settings.

Implementations register a session factory from a build-tagged file in
`pkg/cryptoprovider`, alongside a provider-specific builder registration in
`poseidon/agentfunctions`. Adding a provider does not require transport changes.

## Linking TCP agents

When a parent links a TCP child, it learns which callback the connection
belongs to from Mythic's reply to the child's first message. If the parent uses
a crypto provider and Mythic replaces the reply that carries it with an error,
the parent never learns. Mythic replaces a reply the provider cannot seal, for
example one over the provider's message limit because large tasks waited for
the child or its own P2P children while it was unlinked. It also replaces a
reply whose processing a Mythic restart interrupted. The parent then drops
everything Mythic sends the child, `unlink_tcp` cannot find the child, and the
child and its P2P children stay unreachable. The event-log warning about the
replaced reply names the parent, not the child. Run `link_tcp` for the child
again: the reply to the new connection's first message tells the parent the
child's callback. Tasks sent to the child or its P2P children before then stay
in "agent processing" unless Mythic marked them failed with the replaced reply;
issue them again.
