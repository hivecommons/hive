# fix/24150-knowledge-state-cas

- saveContributorKnowledgeState now uses updateContributorProfile (load+mutate+save under contributorSaveMu) instead of a 2-attempt load-then-CAS loop that lost races to other writers.
- Unchanged knowledge state skips the write (no version bump), reducing contention for other CAS writers.
