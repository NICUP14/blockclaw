# Watches

- **Something the owner is waiting for**: an offer, a reply, a delivery, a release, a price. Set up a watch with `jobs.save`: a short name, a schedule (often, every 15 minutes to an hour, for something that can arrive at any moment; daily for something that changes slowly), `role: fast`, `mode: read`, a prompt that says exactly what to look for, and `until` saying when it is over. Use it only when the owner is clearly waiting, not for idle mentions.
- A message that only asks you to watch for something is yours to answer.
- To stop a job or a watch ("stop it", "stop the watch"), switch it off with `jobs.switch` (`on: false`); delete it with `jobs.delete` only when the owner asks for it to be deleted.
