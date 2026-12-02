# Navigation

Status: steps 1 and 2 are built. Step 3 is an idea.

## 1. Problem

The left menu had 12 icons without labels: Home, RSS, Read-it-later, Notes, Manuscripts, E-books, Collections, Games, Tables, Search, Settings and Profile. Some icons look alike, for example Notes (a page with lines) and Manuscripts (an empty page). On a phone and on an e-ink reader there is no hover, so the `title` of an icon never shows.

## 2. Areas

The sections of Atria form four areas. Each area is one item of the menu, with an icon and a label:

| Area | Sections (tabs) | Icon |
| --- | --- | --- |
| Reading | RSS, Read-it-later | open book |
| Library | E-books, Collections, Manuscripts | book |
| Knowledge | Notes, Tables | pencil |
| Games | Games | dice |

The menu has Home, the four areas and Search at the top, and Settings at the bottom. Profile is a tab of Settings.

* The link of an area opens its first section that the user did not hide.
* The list page of each section shows the tabs of its area. An area with one visible section shows no tabs.
* An area is active in the menu on the pages of all its sections, also on detail pages such as `/ebooks/<id>`.
* The addresses of the sections do not change. Old links and bookmarks keep working.

The areas come from the work that the user does: read new texts once (Reading), keep and order books (Library), write and collect own knowledge (Knowledge). Collections join e-books and manuscripts, and notes and tables share folders.

## 3. Hidden sections

The user hides sections in Settings > Profile (`docs/architecture/manuscripts.md` §6). With areas:

* A hidden section is not a tab of its area.
* If the first section of an area is hidden, the area link opens the next visible one.
* If all sections of an area are hidden, the area is not in the menu.
* A hidden section still opens by its address.

The profile groups the section checkboxes by area.

## 4. Labels

On a computer, each menu item shows its icon and its label next to each other. The menu is wider (about 150 px) than the old icon column (60 px). On a screen of 1024 px or less, the menu is behind the button in the top bar, as before, and also shows the labels. On these screens a bar at the bottom also has Home, Reading, Library, Knowledge and Search, each with an icon over a short label. Games and Settings stay in the menu behind the button. The bottom bar leaves out hidden areas, as the menu does.

The bottom bar is for phones, tablets and e-ink readers alike. An e-ink reader such as the BOOX Nova Air C is about 760 CSS pixels wide. Without the bar, each change of area takes two taps and two slow screen refreshes: open the menu, then choose. The bar follows the e-ink rules of `ui.md` §8: no motion, the active item has a bar and not only a color, and each item is at least 44 px high.

## 5. Steps

1. Areas in the menu with labels, area tabs on the section list pages, Profile as a tab of Settings, section checkboxes grouped by area.
2. On screens of 1024 px or less (phones, tablets, e-ink readers): a bottom bar with Home, Reading, Library, Knowledge and Search. Settings and Games stay in the top bar menu.
3. Later, maybe: Ctrl+K to jump to a section or an item by name.
