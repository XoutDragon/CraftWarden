# License

Copyright (c) 2026 XoutDragon

CraftWarden is free software, under the
[GNU Affero General Public License, version 3](LICENSE) only
(`AGPL-3.0-only`), with the two additions below. It comes without any warranty.

In short, which the license itself decides where they differ:

- You may run it for anyone, on as many servers as you like, for free or for
  money.
- You may change it and pass it on. Whoever gets a changed version from you, or
  uses one over a network, has to be offered its source under this license.
- Running it unchanged asks nothing of you.

If you change it and others use your version, make its source available and
point **Get the source code** on the Help page (`web/help.html`) to it.

## Addition 1: extensions may have any license

This is an additional permission under section 7 of the license.

An **extension** is a separate program, also called a CraftWarden plugin, that
works with CraftWarden through the interface described in
[PLUGINS.md](PLUGINS.md): a package that CraftWarden starts as its own process,
and messages over its standard input and output.

As a special exception, the copyright holders of CraftWarden give you permission
to make extensions, to run them with CraftWarden, and to pass them on, alone or
together with CraftWarden, under terms of your choice. Using that interface does
not bring an extension under CraftWarden's license.

This does not cover other parts of CraftWarden that are copied into an
extension, or changes to CraftWarden itself. If you change CraftWarden, you may
keep this exception in your version or remove it.

The parts meant to be copied into an extension have a license of their own,
[MIT No Attribution](pluginkit/LICENSE), which asks for nothing in return, not
even a notice:

- `pluginkit/`
- `starter/`, and what `craftwarden plugin new` makes from it
- `plugins/example/`
- `PLUGINS.md`

The Discord bridge in `plugins/discord/` and the world map in
`plugins/bluemap/` are part of CraftWarden and have its license. BlueMap itself
is not included: the world map downloads it, and it has its own license (MIT).

## Addition 2: changed versions need another name

These are additional terms under section 7(c) and 7(e) of the license.

The license gives no right to use the name CraftWarden or its logo, the
block-shaped Earth in `web/icon.svg` and `web/art/earth.svg`, as the name or
logo of anything else. If you pass on a changed version, or let others use one
over a network, give it another name and logo, so that nobody takes it for the
original.

You can still:

- say that yours is based on CraftWarden, or works with it
- keep the name in copyright notices, credits, file names and code
- use it in a copy made to send changes back
- pass on or host CraftWarden unchanged under its own name
- give your own panel any name and logo on its Branding page, which is not a
  changed version

## What others made

The libraries and the font inside CraftWarden have their own licenses, in
[THIRD-PARTY-NOTICES.txt](THIRD-PARTY-NOTICES.txt). Minecraft, Java, Paper and
the other software CraftWarden downloads are not part of it and have their own
terms.

CraftWarden is not an official Minecraft product. It is not approved by or
associated with Mojang or Microsoft.

## Sending changes

By sending a change to this repository you agree that it may be used under the
license of the files it changes, with the additions above.
