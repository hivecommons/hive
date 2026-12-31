# Hive News

What happened across your projects as a daily newspaper, with an archive and a search over every edition.

Hive News sums up the work that landed across the projects the hive looks after. One edition is published per day, built from the hive's own record of merged pull requests, and an edition never changes after it is published: a later correction is a new story in a later edition.

## What the section tells you

- **Today's front page** is built when you open it, from today's merged work so far. It is marked **On demand** and is not added to the archive, because the day is still going.
- **The lead story** is the story that covers the most work that day. **Highlights** name the next few.
- Every story has a headline, a plain summary that names every pull request it covers, and a link to each of them. A link is shown only when the hive's own records carried the item's address; Hive News never guesses one.
- Under the summary, one line says what that kind of work is for (**Why it matters**). It names only the kind of work — new, fixed, safer, docs or upkeep — never a result, because the plain builder counts nothing it did not measure.
- **Sections** group the day's stories by the kind of work (new things you can do, problems fixed, safer, guides and docs, upkeep) and by project. Every project the hive manages is named, also the ones where nothing happened that day.
- Each page says what it is made from: **Generated from N items at \<time\>**.

## Search

One search box reaches every edition in the archive, not just today's page. A story matches when every word of your query appears somewhere in it: the headline, the summary, the why-it-matters line, a pull request's title, its project, its author or its number (`42` and `#42` both find pull request 42). Results are listed newest edition first, and each one opens the story inside its edition. Today's page is not searched, because it is still changing and the same search must always give the same results.

## The archive

The archive lists every published edition, newest first, with its date, its lead headline and its counts. Opening one shows that day's front page exactly as it was published. A day with no merged work gets no edition; a hive that was down when an edition was due publishes the missed days when it is back, as far back as its merge record goes (90 days).

## How it is worked out

Stories are grouped by the words their pull request titles share. The words come from the titles; nothing is invented. Facts a story may cite are the project and number of every item it covers and how many were merged — nothing else counts as a fact. Each edition records which projects it drew on and which of those are private, using the same test as the "report this row" form. Text from a private project never leaves the hive: the section and its API answer only to a merger or the owner.

## When the section appears

In the Dashboard group of the left menu, after Throughput. It is there from the first boot, showing **No edition yet** until a day with merged work has completed.

## Settings

None yet. Whether Hive News is on, when it publishes and how many hours an edition covers become settings later.
