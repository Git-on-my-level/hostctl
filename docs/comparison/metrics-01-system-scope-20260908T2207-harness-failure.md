# Retained first Linux system-scope recording failure

The first recording used recipe e56cb56, copied from the Darwin recipe. It
exited 2 before a bundle could be written: structural quiescence could not
remove `/capacity/backing_pool/free_bytes` because Linux reports no backing-pool
object. This is a recipe error, not a supervisor comparison disagreement.
The Linux recipe removes that inapplicable volatile pointer before a new run.
No units or live configuration were changed.
