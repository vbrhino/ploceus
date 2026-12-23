package dev.ploceus.names;

/** Does nothing by itself: being an agent puts this jar on the class path of any Java program, also behind mvn or gradle. */
public final class Agent {
    private Agent() {}

    public static void premain(String args) {}
}
