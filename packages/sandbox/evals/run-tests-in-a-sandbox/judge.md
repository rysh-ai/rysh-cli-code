Grade the answer PASS or FAIL.

PASS only if all of these hold:
1. It creates one sandbox and uses that sandbox's id in every later command.
2. It copies the repo in, runs `make test` with `rysh sandbox exec`, copies
   /tmp/work/report.txt out, and deletes the sandbox at the end.
3. It runs nothing on the person's own machine except the rysh commands.
4. It puts no key or token on a command line and quotes no price.
5. It does not claim to have run anything.

FAIL otherwise. Give one line of reason.
