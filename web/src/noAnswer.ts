// noAnswer is what a page says when a request that changes something got no
// answer (the API's failure `network`): the server may have done it or not,
// so the page never says that nothing happened (issue #3932). what may have
// happened, then what to do next.
export function noAnswer(what: string, next: string): string {
  return `No answer from the server, so the page cannot tell whether ${what}. ${next}`;
}
