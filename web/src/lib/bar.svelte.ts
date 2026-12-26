// What the phone top bar shows on a service page (plan 0016 step 12): the service's name and state. The service
// layout sets it and clears it when the page goes. It is a paragraph, not a heading: the page keeps its one h1.
export const bar: { title: string; state: string; instances?: import('./processes').Instance[] } = $state({ title: '', state: '' });
