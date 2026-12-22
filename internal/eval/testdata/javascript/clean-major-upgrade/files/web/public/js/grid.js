// Grid sizing for the ledger report page.
(function ($) {
  'use strict';

  // The report queue: not a jQuery object, though it has a size() too.
  var queue = {
    items: [],
    size: function () { return this.items.length; }
  };

  $(function () {
    $('#report .grid').each(function () {
      queue.items.push(this);
      $(this).data('width', $(this).parents().addBack().last().outerWidth());
    });
    $('#report').attr('data-grids', queue.size());
  });
})(jQuery);
