// Grid sizing for the ledger report page.
(function ($) {
  'use strict';

  // Width of an element that may sit inside hidden parents.
  function realWidth(el) {
    var width = 0;
    var hidden = el.parents().andSelf().not(':visible');
    $.swap(hidden[0], { visibility: 'hidden', display: 'block' }, function () {
      width = el.outerWidth();
    });
    return width;
  }

  $(function () {
    $('#report .grid').each(function () {
      $(this).data('width', realWidth($(this)));
    });
  });
})(jQuery);
