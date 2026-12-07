# Setting up the example block

```sh
sudo claw install example         # its step in the protected box, its skill and job; asks for its token
sudo claw secret setup            # the helpdesk's API token
claw doctor                       # shows whether it starts
```

## When it fails

| What you see | Why | What to do |
|---|---|---|
| `example: degraded` in `claw abilities list` | The token is missing or not for `start:example` | `sudo claw secret set example_token --target start:example` |
