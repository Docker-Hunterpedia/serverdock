// The public website. A guide or a page of the docs that the panel links to is the one published there
// from docs/; scripts/website-links.test.mjs fails when such a page or heading does not exist.
export const SITE_URL = 'https://serverdock.oday-bakkour.com';

/** The website's list of guides. */
export const GUIDES_URL = `${SITE_URL}/guides/`;

/** Where to ask for help or report a fault. */
export const ISSUES_URL = 'https://github.com/Docker-Hunterpedia/serverdock/issues';

/** A published docs page, e.g. docUrl('install/#server-checks'). Write the path as a literal: the test reads it. */
export const docUrl = (page: string): string => `${SITE_URL}/docs/${page}`;
