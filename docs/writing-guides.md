# How to write a guide

A guide takes somebody who has never seen the page from the menu to the finished result. [Turn on the server's firewall](guides/firewall.md) is the example to copy.

## The parts, in this order

1. **Title and two or three sentences:** what you get, and where it is in the menu.
2. **You need / It takes:** what must be there before the first step, and the time.
3. **Step by step:** one `###` heading for each step, numbered, with one action and one picture. The first step starts at the menu. The last one shows how to see that it worked.
4. **Other tasks** on the same page, each with its own short numbered list.
5. **If something goes wrong:** a table with what you see and what to do.
6. **On the server**, when there are commands, and **Good to know** for limits and details.

Keep every fact, warning and limit of a guide when you rewrite it. Say only what the code does: look it up.

## Words

- Short sentences and everyday words. Explain a technical word the first time.
- Write a button or a field as it is on the screen, in bold: press **Keep**.
- Say what happens after a press, and what does not happen yet.
- Say how to go back.

## Pictures

- One for each step where somebody has to find something. None for a step in a terminal: show the command.
- Ring what to press. With more than one ring, each has a number, and the text says the number: press **Keep** (1).
- Two or three rings at most. The first picture shows the whole window with the menu; the others only the card or the window in question.
- The text alone must be enough, and the alternative text says what is highlighted.

The pictures are listed in `site/scripts/guide-shots/`, one file for each guide, and are taken from the demo, which has example data only:

```sh
(cd web && npm run demo)
(cd site && PW_CHANNEL=chrome node scripts/guide-screens.mjs http://localhost:5190 firewall)
```

When the demo does not have the state you need, change the answer for that one picture, as `firewall()` in `_helpers.mjs` does. Look at every picture before you publish it. Delete the pictures no guide uses.
